// Copyright 2018-2021 CERN
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// In applying this license, CERN does not waive the privileges and immunities
// granted to it by virtue of its status as an Intergovernmental Organization
// or submit itself to any jurisdiction.

package tree_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"time"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/owncloud/reva/v2/pkg/errtypes"
	"github.com/owncloud/reva/v2/pkg/storage"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/timemanager"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/lookup"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/metadata"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/metadata/prefixes"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/node"
	helpers "github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/testhelpers"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/tree"
	"github.com/owncloud/reva/v2/pkg/store"
	"github.com/rogpeppe/go-internal/lockedfile"
	"github.com/stretchr/testify/mock"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// renameFailBackend wraps a metadata.Backend and injects a failure on Rename (OCISDEV-817)
type renameFailBackend struct{ metadata.Backend }

func (b renameFailBackend) Rename(_, _ string) error { return errors.New("injected rename error") }

var _ = Describe("Tree", func() {
	var (
		env *helpers.TestEnv

		t *tree.Tree

		envConfig map[string]interface{}
	)

	BeforeEach(func() {
		envConfig = nil
	})

	JustBeforeEach(func() {
		var err error
		env, err = helpers.NewTestEnv(envConfig)
		Expect(err).ToNot(HaveOccurred())
		t = env.Tree
		env.Permissions.On("AssemblePermissions", mock.Anything, mock.Anything, mock.Anything).Return(&provider.ResourcePermissions{
			Stat:            true,
			CreateContainer: true,
		}, nil).Maybe()
	})

	AfterEach(func() {
		if env != nil {
			env.Cleanup()
		}
	})

	Context("with an existingfile", func() {
		var (
			n            *node.Node
			originalPath = "dir1/file1"
		)

		JustBeforeEach(func() {
			var err error
			n, err = env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
				ResourceId: env.SpaceRootRes,
				Path:       originalPath,
			})
			Expect(err).ToNot(HaveOccurred())
		})

		Describe("Delete", func() {
			Context("when the file was locked", func() {
				JustBeforeEach(func() {
					_, err := os.Stat(n.InternalPath())
					Expect(err).ToNot(HaveOccurred())

					lock := &provider.Lock{
						Type:   provider.LockType_LOCK_TYPE_EXCL,
						User:   env.Owner.Id,
						LockId: uuid.New().String(),
					}
					Expect(n.SetLock(env.Ctx, lock)).To(Succeed())
					Expect(t.Delete(env.Ctx, n)).To(Succeed())

					_, err = os.Stat(n.InternalPath())
					Expect(err).To(HaveOccurred())
				})

				It("also removes the lock file", func() {
					_, err := os.Stat(n.LockFilePath())
					Expect(err).To(HaveOccurred())
				})
			})

			Context("when the file was not locked", func() {
				JustBeforeEach(func() {
					_, err := os.Stat(n.InternalPath())
					Expect(err).ToNot(HaveOccurred())

					Expect(t.Delete(env.Ctx, n)).To(Succeed())

					_, err = os.Stat(n.InternalPath())
					Expect(err).To(HaveOccurred())
				})

				It("moves the file to the trash", func() {
					trashPath := path.Join(env.Root, "spaces", lookup.Pathify(n.SpaceRoot.ID, 1, 2), "trash", lookup.Pathify(n.ID, 4, 2))
					_, err := os.Stat(trashPath)
					Expect(err).ToNot(HaveOccurred())
				})

				It("removes the file from its original location", func() {
					_, err := os.Stat(n.InternalPath())
					Expect(err).To(HaveOccurred())
				})

				It("sets the trash origin xattr", func() {
					trashPath := path.Join(env.Root, "spaces", lookup.Pathify(n.SpaceRoot.ID, 1, 2), "trash", lookup.Pathify(n.ID, 4, 2))
					resolveTrashPath, err := filepath.EvalSymlinks(trashPath)
					Expect(err).ToNot(HaveOccurred())

					attr, err := env.Lookup.MetadataBackend().Get(env.Ctx, resolveTrashPath, prefixes.TrashOriginAttr)
					Expect(err).ToNot(HaveOccurred())
					Expect(string(attr)).To(Equal("/dir1/file1"))
				})

				It("does not delete the blob from the blobstore", func() {
					env.Blobstore.AssertNotCalled(GinkgoT(), "Delete", mock.AnythingOfType("*node.Node"))
				})
			})

			// OCISDEV-817: trash symlink must be removed when MetadataBackend.Rename fails mid-delete.
			// This is the exact path observed in the SE-1149 production incident.
			Context("when MetadataBackend.Rename fails", func() {
				It("rolls back the trash symlink", func() {
					log := &zerolog.Logger{}
					lu := lookup.New(renameFailBackend{env.Lookup.MetadataBackend()}, env.Options, &timemanager.Manager{})
					failTree := tree.New(lu, env.Blobstore, env.Options, store.Create(), log)

					file, err := lu.NodeFromResource(env.Ctx, &provider.Reference{
						ResourceId: env.SpaceRootRes,
						Path:       "dir1/file1",
					})
					Expect(err).ToNot(HaveOccurred())

					Expect(failTree.Delete(env.Ctx, file)).To(HaveOccurred())

					trashLink := path.Join(env.Root, "spaces", lookup.Pathify(file.SpaceRoot.ID, 1, 2), "trash", lookup.Pathify(file.ID, 4, 2))
					_, statErr := os.Lstat(trashLink)
					Expect(os.IsNotExist(statErr)).To(BeTrue())
				})
			})

			// OCISDEV-817: trash symlink must be removed when os.Rename fails mid-delete.
			// chmod 0500 on the node's parent dir blocks rename but allows xattr writes (tested on macOS + Linux).
			Context("when os.Rename fails", func() {
				It("rolls back the trash symlink", func() {
					nodeDir := filepath.Dir(n.InternalPath())
					Expect(os.Chmod(nodeDir, 0o500)).To(Succeed())
					defer os.Chmod(nodeDir, 0o700)

					Expect(t.Delete(env.Ctx, n)).To(HaveOccurred())

					trashLink := path.Join(env.Root, "spaces", lookup.Pathify(n.SpaceRoot.ID, 1, 2), "trash", lookup.Pathify(n.ID, 4, 2))
					_, statErr := os.Lstat(trashLink)
					Expect(os.IsNotExist(statErr)).To(BeTrue())
				})
			})

			// OCISDEV-817: trash symlink and node rename must be rolled back when removing
			// the parent-dir entry fails (path #3). chmod 0500 on n.ParentPath() blocks
			// os.Remove(path) while all prior steps succeed.
			Context("when os.Remove of parent entry fails", func() {
				It("rolls back the trash symlink and node rename", func() {
					Expect(os.Chmod(n.ParentPath(), 0o500)).To(Succeed())
					defer os.Chmod(n.ParentPath(), 0o700)

					Expect(t.Delete(env.Ctx, n)).To(HaveOccurred())

					trashLink := path.Join(env.Root, "spaces", lookup.Pathify(n.SpaceRoot.ID, 1, 2), "trash", lookup.Pathify(n.ID, 4, 2))
					_, statErr := os.Lstat(trashLink)
					Expect(os.IsNotExist(statErr)).To(BeTrue())

					_, err := os.Stat(n.InternalPath())
					Expect(err).ToNot(HaveOccurred())
				})
			})
		})

		Context("that was deleted", func() {
			var (
				trashPath string
			)

			JustBeforeEach(func() {
				env.Blobstore.On("Delete", mock.AnythingOfType("*node.Node")).Return(nil)
				trashPath = path.Join(env.Root, "spaces", lookup.Pathify(n.SpaceRoot.ID, 1, 2), "trash", lookup.Pathify(n.ID, 4, 2))
				Expect(t.Delete(env.Ctx, n)).To(Succeed())
			})

			Describe("PurgeRecycleItemFunc", func() {
				JustBeforeEach(func() {
					_, err := os.Stat(trashPath)
					Expect(err).ToNot(HaveOccurred())

					_, purgeFunc, err := t.PurgeRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "")
					Expect(err).ToNot(HaveOccurred())
					Expect(purgeFunc()).To(Succeed())
				})

				It("removes the file from the trash", func() {
					_, err := os.Stat(trashPath)
					Expect(err).To(HaveOccurred())
				})

				It("deletes the blob from the blobstore", func() {
					env.Blobstore.AssertCalled(GinkgoT(), "Delete", mock.AnythingOfType("*node.Node"))
				})
			})

			Describe("RestoreRecycleItemFunc", func() {
				JustBeforeEach(func() {
					_, err := os.Stat(trashPath)
					Expect(err).ToNot(HaveOccurred())
					_, err = os.Stat(n.InternalPath())
					Expect(err).To(HaveOccurred())
				})

				It("restores the file to its original location if the targetPath is empty", func() {
					_, _, restoreFunc, err := t.RestoreRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "", nil)
					Expect(err).ToNot(HaveOccurred())

					Expect(restoreFunc()).To(Succeed())

					originalNode, err := env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
						ResourceId: env.SpaceRootRes,
						Path:       originalPath,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(originalNode.Exists).To(BeTrue())
				})

				It("restores files to different locations", func() {
					ref := &provider.Reference{
						ResourceId: env.SpaceRootRes,
						Path:       "dir1/newLocation",
					}
					dest, err := env.Lookup.NodeFromResource(env.Ctx, ref)
					Expect(err).ToNot(HaveOccurred())

					_, _, restoreFunc, err := t.RestoreRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "", dest)
					Expect(err).ToNot(HaveOccurred())

					Expect(restoreFunc()).To(Succeed())

					newNode, err := env.Lookup.NodeFromResource(env.Ctx, ref)
					Expect(err).ToNot(HaveOccurred())
					Expect(newNode.Exists).To(BeTrue())

					ref.Path = originalPath
					originalNode, err := env.Lookup.NodeFromResource(env.Ctx, ref)
					Expect(err).ToNot(HaveOccurred())
					Expect(originalNode.Exists).To(BeFalse())
				})

				It("removes the file from the trash", func() {
					_, _, restoreFunc, err := t.RestoreRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "", nil)
					Expect(err).ToNot(HaveOccurred())

					Expect(restoreFunc()).To(Succeed())

					_, err = os.Stat(trashPath)
					Expect(err).To(HaveOccurred())
				})
			})
		})
	})

	// OCISDEV-1658: the messagepack backend keeps the .mlock file while the node exists.
	// Delete keeps it, because other requests can still hold the lock.
	Context("with an existing file and the messagepack metadata backend", func() {
		var (
			n *node.Node
		)

		BeforeEach(func() {
			envConfig = map[string]interface{}{
				"metadata_backend": "messagepack",
				// the metadata cache is shared in the process: use a new database for each env
				"filemetadatacache": map[string]interface{}{"cache_database": uuid.New().String()},
			}
		})

		JustBeforeEach(func() {
			var err error
			n, err = env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
				ResourceId: env.SpaceRootRes,
				Path:       "dir1/file1",
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(n.Exists).To(BeTrue())
		})

		Describe("Delete", func() {
			JustBeforeEach(func() {
				Expect(t.Delete(env.Ctx, n)).To(Succeed())
			})

			It("moves the metadata file away from the original location", func() {
				Expect(env.Lookup.MetadataBackend().MetadataPath(n.InternalPath())).ToNot(BeAnExistingFile())
			})

			It("keeps the lock file at the original location", func() {
				Expect(env.Lookup.MetadataBackend().LockfilePath(n.InternalPath())).To(BeAnExistingFile())
			})
		})
	})

	// OCISDEV-1658: a purge from the trash bin must not leave files of the node behind.
	for _, backend := range []string{"messagepack", "xattrs"} {
		Context("with an existing file with a revision and the "+backend+" metadata backend", func() {
			const revisionBlobID = "revision-blob-id"

			var (
				n            *node.Node
				revisionPath string
				// suffixes of files to create next to the revision, for example stale lock files
				revisionSideFiles []string
				// add an older revision without metadata, for example a leftover of a crash
				addBrokenRevision bool
				// make the blobstore fail to delete the blob of the node
				failNodeBlobDelete bool
				// remove the metadata file of the trashed node, the metadata cache still has the attributes
				removeTrashedMetadataFile bool
				// make the removal of the revision fail
				failRevisionRemove bool
			)

			BeforeEach(func() {
				envConfig = map[string]interface{}{
					"metadata_backend": backend,
					// the metadata cache is shared in the process: use a new database for each env
					"filemetadatacache": map[string]interface{}{"cache_database": uuid.New().String()},
				}
				revisionSideFiles = nil
				addBrokenRevision = false
				failNodeBlobDelete = false
				removeTrashedMetadataFile = false
				failRevisionRemove = false
			})

			JustBeforeEach(func() {
				var err error
				n, err = env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())
				Expect(n.Exists).To(BeTrue())

				if failNodeBlobDelete {
					// register it before the generic expectation: the mock uses the first match
					env.Blobstore.On("Delete", mock.MatchedBy(func(bn *node.Node) bool {
						return bn.BlobID == n.BlobID
					})).Return(errtypes.InternalError("blobstore is not available"))
				}
				env.Blobstore.On("Delete", mock.Anything).Return(nil)

				revisionPath = n.InternalPath() + node.RevisionIDDelimiter + "2026-11-10T08:43:15.41023Z"
				if failRevisionRemove {
					// os.RemoveAll cannot remove a file in a read-only directory
					locked := filepath.Join(revisionPath, "locked")
					Expect(os.MkdirAll(locked, 0700)).To(Succeed())
					Expect(os.WriteFile(filepath.Join(locked, "file"), []byte{}, 0600)).To(Succeed())
					Expect(os.Chmod(locked, 0500)).To(Succeed())
				} else {
					Expect(os.WriteFile(revisionPath, []byte{}, 0600)).To(Succeed())
				}
				Expect(env.Lookup.MetadataBackend().SetMultiple(env.Ctx, revisionPath, map[string][]byte{
					prefixes.BlobIDAttr:   []byte(revisionBlobID),
					prefixes.BlobsizeAttr: []byte("3"),
				}, true)).To(Succeed())
				for _, suffix := range revisionSideFiles {
					Expect(os.WriteFile(revisionPath+suffix, []byte{}, 0600)).To(Succeed())
				}
				if addBrokenRevision {
					brokenRevisionPath := n.InternalPath() + node.RevisionIDDelimiter + "2026-11-09T08:43:15.41023Z"
					Expect(os.WriteFile(brokenRevisionPath, []byte{}, 0600)).To(Succeed())
				}

				Expect(t.Delete(env.Ctx, n)).To(Succeed())

				if removeTrashedMetadataFile {
					metadataFiles, err := filepath.Glob(n.InternalPath() + node.TrashIDDelimiter + "*.mpk")
					Expect(err).ToNot(HaveOccurred())
					Expect(metadataFiles).To(HaveLen(1))
					Expect(os.Remove(metadataFiles[0])).To(Succeed())
				}

				_, purgeFunc, err := t.PurgeRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "")
				Expect(err).ToNot(HaveOccurred())
				Expect(purgeFunc()).To(Succeed())
			})

			It("leaves no files of the node behind", func() {
				leftovers, err := filepath.Glob(n.InternalPath() + "*")
				Expect(err).ToNot(HaveOccurred())
				Expect(leftovers).To(BeEmpty())
			})

			It("deletes the blob of the revision", func() {
				env.Blobstore.AssertCalled(GinkgoT(), "Delete", mock.MatchedBy(func(bn *node.Node) bool {
					return bn.BlobID == revisionBlobID
				}))
			})

			Context("with stale lock files next to the revision", func() {
				BeforeEach(func() {
					// a crash can leave the lock file of the metadata backend and of the old filelocks package
					revisionSideFiles = []string{".mlock", ".flock"}
				})

				It("leaves no files of the node behind", func() {
					leftovers, err := filepath.Glob(n.InternalPath() + "*")
					Expect(err).ToNot(HaveOccurred())
					Expect(leftovers).To(BeEmpty())
				})
			})

			Context("with an older revision without metadata", func() {
				BeforeEach(func() {
					addBrokenRevision = true
				})

				It("leaves no files of the node behind", func() {
					leftovers, err := filepath.Glob(n.InternalPath() + "*")
					Expect(err).ToNot(HaveOccurred())
					Expect(leftovers).To(BeEmpty())
				})

				It("deletes the blob of the valid revision", func() {
					env.Blobstore.AssertCalled(GinkgoT(), "Delete", mock.MatchedBy(func(bn *node.Node) bool {
						return bn.BlobID == revisionBlobID
					}))
				})
			})

			Context("when the blobstore fails to delete the blob of the node", func() {
				BeforeEach(func() {
					failNodeBlobDelete = true
				})

				It("leaves no files of the node behind", func() {
					leftovers, err := filepath.Glob(n.InternalPath() + "*")
					Expect(err).ToNot(HaveOccurred())
					Expect(leftovers).To(BeEmpty())
				})

				It("deletes the blob of the revision", func() {
					env.Blobstore.AssertCalled(GinkgoT(), "Delete", mock.MatchedBy(func(bn *node.Node) bool {
						return bn.BlobID == revisionBlobID
					}))
				})

				It("removes the item from the trash bin", func() {
					_, _, err := t.PurgeRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "")
					Expect(err).To(HaveOccurred())
				})
			})

			// The xattrs backend stores the metadata in the node file, so it has no metadata file that can be missing.
			if backend == "messagepack" {
				Context("when the revision cannot be removed", func() {
					BeforeEach(func() {
						if os.Geteuid() == 0 {
							Skip("root can remove a file in a read-only directory")
						}
						failRevisionRemove = true
					})

					AfterEach(func() {
						// let the env cleanup remove the revision
						_ = os.Chmod(filepath.Join(revisionPath, "locked"), 0700)
					})

					It("keeps the metadata file of the revision", func() {
						// without the metadata the blob of the revision is lost
						Expect(revisionPath).To(BeADirectory())
						Expect(env.Lookup.MetadataBackend().MetadataPath(revisionPath)).To(BeAnExistingFile())
					})
				})

				Context("when the metadata file of the trashed node is missing", func() {
					BeforeEach(func() {
						removeTrashedMetadataFile = true
					})

					It("leaves no files of the node behind", func() {
						leftovers, err := filepath.Glob(n.InternalPath() + "*")
						Expect(err).ToNot(HaveOccurred())
						Expect(leftovers).To(BeEmpty())
					})

					It("deletes the blob of the revision", func() {
						env.Blobstore.AssertCalled(GinkgoT(), "Delete", mock.MatchedBy(func(bn *node.Node) bool {
							return bn.BlobID == revisionBlobID
						}))
					})

					It("removes the item from the trash bin", func() {
						_, _, err := t.PurgeRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "")
						Expect(err).To(HaveOccurred())
					})
				})
			}
		})

		Context("with a deleted file and the "+backend+" metadata backend", func() {
			var (
				n *node.Node
			)

			BeforeEach(func() {
				envConfig = map[string]interface{}{
					"metadata_backend": backend,
					// the metadata cache is shared in the process: use a new database for each env
					"filemetadatacache": map[string]interface{}{"cache_database": uuid.New().String()},
				}
			})

			JustBeforeEach(func() {
				var err error
				n, err = env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())
				Expect(n.Exists).To(BeTrue())
				env.Blobstore.On("Delete", mock.Anything).Return(nil)

				Expect(t.Delete(env.Ctx, n)).To(Succeed())
			})

			It("purges the item without an error log", func() {
				var logs bytes.Buffer
				logger := zerolog.New(&logs)
				ctx := logger.WithContext(env.Ctx)

				_, purgeFunc, err := t.PurgeRecycleItemFunc(ctx, n.SpaceRoot.ID, n.ID, "")
				Expect(err).ToNot(HaveOccurred())
				Expect(purgeFunc()).To(Succeed())

				Expect(logs.String()).ToNot(ContainSubstring(`"level":"error"`))
			})
		})

		Context("with a storage root that is not a valid glob pattern and the "+backend+" metadata backend", func() {
			var (
				n *node.Node
			)

			BeforeEach(func() {
				parent, err := os.MkdirTemp(os.TempDir(), "reva-unit-tests-*")
				Expect(err).ToNot(HaveOccurred())
				DeferCleanup(func() { _ = os.RemoveAll(parent) })
				// an unbalanced '[' makes filepath.Glob return ErrBadPattern
				root := filepath.Join(parent, "root[")
				Expect(os.MkdirAll(root, 0700)).To(Succeed())

				envConfig = map[string]interface{}{
					"root":             root,
					"metadata_backend": backend,
					// the metadata cache is shared in the process: use a new database for each env
					"filemetadatacache": map[string]interface{}{"cache_database": uuid.New().String()},
				}
			})

			JustBeforeEach(func() {
				var err error
				n, err = env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())
				Expect(n.Exists).To(BeTrue())
				env.Blobstore.On("Delete", mock.Anything).Return(nil)

				Expect(t.Delete(env.Ctx, n)).To(Succeed())
			})

			It("removes the item from the trash bin", func() {
				_, purgeFunc, err := t.PurgeRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "")
				Expect(err).ToNot(HaveOccurred())
				Expect(purgeFunc()).To(Succeed())

				_, _, err = t.PurgeRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "")
				Expect(err).To(HaveOccurred())
			})
		})

		Context("with a deleted file, a request that holds its lock and the "+backend+" metadata backend", func() {
			var (
				n    *node.Node
				held *lockedfile.File
			)

			BeforeEach(func() {
				envConfig = map[string]interface{}{
					"metadata_backend": backend,
					// the metadata cache is shared in the process: use a new database for each env
					"filemetadatacache": map[string]interface{}{"cache_database": uuid.New().String()},
				}
			})

			JustBeforeEach(func() {
				var err error
				n, err = env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())
				Expect(n.Exists).To(BeTrue())
				env.Blobstore.On("Delete", mock.Anything).Return(nil)

				Expect(t.Delete(env.Ctx, n)).To(Succeed())

				// a request, for example an upload rollback, locks the node as RollbackUpload does
				held, err = lockedfile.OpenFile(env.Lookup.MetadataBackend().LockfilePath(n.InternalPath()), os.O_RDWR|os.O_CREATE, 0600)
				Expect(err).ToNot(HaveOccurred())
				// a failed spec must not leave the lock open
				DeferCleanup(func() { _ = held.Close() })
			})

			It("does not let a second request lock the node while the first request holds the lock", func() {
				_, purgeFunc, err := t.PurgeRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "")
				Expect(err).ToNot(HaveOccurred())
				purged := make(chan error, 1)
				go func() { purged <- purgeFunc() }()
				// give a purge that does not wait for the lock the time to remove the lock file
				time.Sleep(100 * time.Millisecond)

				acquired := make(chan *lockedfile.File, 1)
				go func() {
					f, err := lockedfile.OpenFile(env.Lookup.MetadataBackend().LockfilePath(n.InternalPath()), os.O_RDWR|os.O_CREATE, 0600)
					if err == nil {
						acquired <- f
					}
				}()
				var second *lockedfile.File
				// a failed spec must not leave the second lock open
				DeferCleanup(func() {
					if second == nil {
						select {
						case second = <-acquired:
						default:
						}
					}
					if second != nil {
						_ = second.Close()
					}
				})
				Consistently(acquired, 200*time.Millisecond).ShouldNot(Receive(&second), "a second request got the lock while the first request holds it")

				Expect(held.Close()).To(Succeed())
				Eventually(acquired).Should(Receive(&second))
				Expect(second.Close()).To(Succeed())
				second = nil
				Eventually(purged).Should(Receive(BeNil()))

				Expect(env.Lookup.MetadataBackend().LockfilePath(n.InternalPath())).ToNot(BeAnExistingFile())
			})
		})

		Context("with a directory that contains a file with a revision and the "+backend+" metadata backend", func() {
			const revisionBlobID = "revision-blob-id"

			var (
				dir, file, subdir *node.Node
			)

			BeforeEach(func() {
				envConfig = map[string]interface{}{
					"metadata_backend": backend,
					// the metadata cache is shared in the process: use a new database for each env
					"filemetadatacache": map[string]interface{}{"cache_database": uuid.New().String()},
				}
			})

			JustBeforeEach(func() {
				env.Blobstore.On("Delete", mock.Anything).Return(nil)

				lookupNode := func(path string) *node.Node {
					n, err := env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
						ResourceId: env.SpaceRootRes,
						Path:       path,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(n.Exists).To(BeTrue())
					return n
				}
				dir = lookupNode("dir1")
				file = lookupNode("dir1/file1")
				subdir = lookupNode("dir1/subdir1")

				revisionPath := file.InternalPath() + node.RevisionIDDelimiter + "2026-11-10T08:43:15.41023Z"
				Expect(os.WriteFile(revisionPath, []byte{}, 0600)).To(Succeed())
				Expect(env.Lookup.MetadataBackend().SetMultiple(env.Ctx, revisionPath, map[string][]byte{
					prefixes.BlobIDAttr:   []byte(revisionBlobID),
					prefixes.BlobsizeAttr: []byte("3"),
				}, true)).To(Succeed())

				Expect(t.Delete(env.Ctx, dir)).To(Succeed())

				_, purgeFunc, err := t.PurgeRecycleItemFunc(env.Ctx, dir.SpaceRoot.ID, dir.ID, "")
				Expect(err).ToNot(HaveOccurred())
				Expect(purgeFunc()).To(Succeed())
			})

			It("leaves no files of the directory and its children behind", func() {
				for _, n := range []*node.Node{dir, file, subdir} {
					leftovers, err := filepath.Glob(n.InternalPath() + "*")
					Expect(err).ToNot(HaveOccurred())
					Expect(leftovers).To(BeEmpty(), "leftovers of node %s", n.Name)
				}
			})

			It("deletes the blobs of the child file and of its revision", func() {
				for _, blobID := range []string{file.BlobID, revisionBlobID} {
					env.Blobstore.AssertCalled(GinkgoT(), "Delete", mock.MatchedBy(func(bn *node.Node) bool {
						return bn.BlobID == blobID
					}))
				}
			})
		})
	}

	Context("with an empty directory", func() {
		var (
			n *node.Node
		)

		JustBeforeEach(func() {
			var err error
			n, err = env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
				ResourceId: env.SpaceRootRes,
				Path:       "emptydir",
			})
			Expect(err).ToNot(HaveOccurred())
		})

		Describe("TouchFile", func() {
			It("creates a file inside", func() {
				ref := &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "emptydir/newFile",
				}
				fileToBeCreated, err := env.Lookup.NodeFromResource(env.Ctx, ref)
				Expect(err).ToNot(HaveOccurred())
				Expect(fileToBeCreated.Exists).To(BeFalse())

				err = t.TouchFile(env.Ctx, fileToBeCreated, false, "")
				Expect(err).ToNot(HaveOccurred())

				existingFile, err := env.Lookup.NodeFromResource(env.Ctx, ref)
				Expect(err).ToNot(HaveOccurred())
				Expect(existingFile.Exists).To(BeTrue())
			})

			// Not the etag: it also follows the dir's own mtime, which the child link changes.
			parentTMTime := func() string {
				dir, err := env.Lookup.NodeFromID(env.Ctx, &provider.ResourceId{SpaceId: n.SpaceID, OpaqueId: n.ID})
				Expect(err).ToNot(HaveOccurred())
				tmtime, _ := dir.XattrString(env.Ctx, prefixes.TreeMTimeAttr)
				return tmtime
			}

			touch := func(ctx context.Context) {
				fileToBeCreated, err := env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "emptydir/newFile",
				})
				Expect(err).ToNot(HaveOccurred())
				Expect(t.TouchFile(ctx, fileToBeCreated, false, "")).To(Succeed())
			}

			It("propagates the new file to its parent", func() {
				before := parentTMTime()

				touch(env.Ctx)

				Expect(parentTMTime()).ToNot(Equal(before))
			})

			It("does not propagate when the context asks it not to", func() {
				before := parentTMTime()

				touch(storage.ContextSkipTouchPropagation(env.Ctx))

				Expect(parentTMTime()).To(Equal(before))
			})
		})

		Describe("InitNewNode", func() {
			newNode := func() *node.Node {
				nn, err := env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "emptydir/newFile",
				})
				Expect(err).ToNot(HaveOccurred())
				nn.ID = uuid.New().String()
				return nn
			}
			nameLink := func(nn *node.Node) string { return filepath.Join(nn.ParentPath(), nn.Name) }

			It("creates the node file and links the name to it", func() {
				nn := newNode()

				unlock, err := t.InitNewNode(env.Ctx, nn, 0)
				Expect(err).ToNot(HaveOccurred())
				Expect(unlock()).To(Succeed())

				Expect(nn.InternalPath()).To(BeAnExistingFile())
				target, err := os.Readlink(nameLink(nn))
				Expect(err).ToNot(HaveOccurred())
				Expect(target).To(HaveSuffix(lookup.Pathify(nn.ID, 4, 2)))
			})

			Context("when another upload took the name", func() {
				It("removes its own node file, keeps the other's link, and releases the lock", func() {
					winner := newNode()
					unlock, err := t.InitNewNode(env.Ctx, winner, 0)
					Expect(err).ToNot(HaveOccurred())
					Expect(unlock()).To(Succeed())

					// Resolving the name now finds the winner, so race it with the same parent and name.
					loser := node.New(winner.SpaceID, uuid.New().String(), winner.ParentID, winner.Name, 0, "", provider.ResourceType_RESOURCE_TYPE_FILE, nil, env.Lookup)
					loser.SpaceRoot = winner.SpaceRoot
					unlock, err = t.InitNewNode(env.Ctx, loser, 0)
					Expect(err).To(BeAssignableToTypeOf(errtypes.AlreadyExists("")))
					Expect(unlock).To(BeNil())

					Expect(loser.InternalPath()).ToNot(BeAnExistingFile())
					Expect(env.Lookup.MetadataBackend().LockfilePath(loser.InternalPath())).ToNot(BeAnExistingFile())
					Expect(winner.InternalPath()).To(BeAnExistingFile())
					target, err := os.Readlink(nameLink(winner))
					Expect(err).ToNot(HaveOccurred())
					Expect(target).To(HaveSuffix(lookup.Pathify(winner.ID, 4, 2)))
				})
			})

			Context("when the quota is exceeded", func() {
				var originalCheckQuota = node.CheckQuota

				BeforeEach(func() {
					node.CheckQuota = func(context.Context, *node.Node, bool, uint64, uint64) (bool, error) {
						return false, errtypes.InsufficientStorage("quota exceeded")
					}
				})
				AfterEach(func() {
					node.CheckQuota = originalCheckQuota
				})

				It("removes its node file, links nothing, and releases the lock", func() {
					nn := newNode()

					unlock, err := t.InitNewNode(env.Ctx, nn, 1)
					Expect(err).To(BeAssignableToTypeOf(errtypes.InsufficientStorage("")))
					Expect(unlock).To(BeNil())

					Expect(nn.InternalPath()).ToNot(BeAnExistingFile())
					Expect(env.Lookup.MetadataBackend().LockfilePath(nn.InternalPath())).ToNot(BeAnExistingFile())
					_, err = os.Lstat(nameLink(nn))
					Expect(os.IsNotExist(err)).To(BeTrue())
				})
			})
		})

		Context("that was deleted", func() {
			var (
				trashPath string
			)

			JustBeforeEach(func() {
				trashPath = path.Join(env.Root, "spaces", lookup.Pathify(n.SpaceRoot.ID, 1, 2), "trash", lookup.Pathify(n.ID, 4, 2))
				Expect(t.Delete(env.Ctx, n)).To(Succeed())

				env.Blobstore.On("Delete", mock.Anything).Return(nil)
			})

			Describe("PurgeRecycleItemFunc", func() {
				JustBeforeEach(func() {
					_, err := os.Stat(trashPath)
					Expect(err).ToNot(HaveOccurred())

					_, purgeFunc, err := t.PurgeRecycleItemFunc(env.Ctx, n.SpaceRoot.ID, n.ID, "")
					Expect(err).ToNot(HaveOccurred())
					Expect(purgeFunc()).To(Succeed())
				})

				It("removes the file from the trash", func() {
					_, err := os.Stat(trashPath)
					Expect(err).To(HaveOccurred())
				})
			})
		})
	})

	Describe("Propagate", func() {
		var dir *node.Node

		JustBeforeEach(func() {
			env.Permissions.On("AssemblePermissions", mock.Anything, mock.Anything, mock.Anything).Return(&provider.ResourcePermissions{
				CreateContainer: true,
				Stat:            true,
			}, nil)

			// Create test dir
			var err error
			dir, err = env.CreateTestDir("testdir", &provider.Reference{ResourceId: env.SpaceRootRes})
			Expect(err).ToNot(HaveOccurred())
		})

		Describe("with TreeTimeAccounting enabled", func() {
			It("sets the tmtime of the parent", func() {
				file, err := env.CreateTestFile("file1", "", dir.ID, dir.SpaceID, 1)
				Expect(err).ToNot(HaveOccurred())

				perms := node.OwnerPermissions()
				riBefore, err := dir.AsResourceInfo(env.Ctx, perms, []string{}, []string{}, false)
				Expect(err).ToNot(HaveOccurred())

				err = env.Tree.Propagate(env.Ctx, file, 0)
				Expect(err).ToNot(HaveOccurred())

				dir, err := env.Lookup.NodeFromID(env.Ctx, &provider.ResourceId{
					StorageId: dir.SpaceID,
					SpaceId:   dir.SpaceID,
					OpaqueId:  dir.ID,
				})
				Expect(err).ToNot(HaveOccurred())
				riAfter, err := dir.AsResourceInfo(env.Ctx, perms, []string{}, []string{}, false)
				Expect(err).ToNot(HaveOccurred())
				Expect(riAfter.Etag).ToNot(Equal(riBefore.Etag))
			})
		})

		Describe("with TreeSizeAccounting enabled", func() {
			It("calculates the size", func() {
				_, err := env.CreateTestFile("file1", "", dir.ID, dir.SpaceID, 1)
				Expect(err).ToNot(HaveOccurred())

				dir, err := env.Lookup.NodeFromID(env.Ctx, &provider.ResourceId{
					StorageId: dir.SpaceID,
					SpaceId:   dir.SpaceID,
					OpaqueId:  dir.ID,
				})
				Expect(err).ToNot(HaveOccurred())
				size, err := dir.GetTreeSize(env.Ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(size).To(Equal(uint64(1)))
			})

			It("considers all files", func() {
				_, err := env.CreateTestFile("file1", "", dir.ID, dir.SpaceID, 1)
				Expect(err).ToNot(HaveOccurred())
				_, err = env.CreateTestFile("file2", "", dir.ID, dir.SpaceID, 100)
				Expect(err).ToNot(HaveOccurred())

				dir, err := env.Lookup.NodeFromID(env.Ctx, &provider.ResourceId{
					StorageId: dir.SpaceID,
					SpaceId:   dir.SpaceID,
					OpaqueId:  dir.ID,
				})
				Expect(err).ToNot(HaveOccurred())
				size, err := dir.GetTreeSize(env.Ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(size).To(Equal(uint64(101)))
			})

			It("adds the size of child directories", func() {
				subdir, err := env.CreateTestDir("testdir/200bytes", &provider.Reference{ResourceId: env.SpaceRootRes})
				Expect(err).ToNot(HaveOccurred())
				err = subdir.SetTreeSize(env.Ctx, uint64(200))
				Expect(err).ToNot(HaveOccurred())
				err = env.Tree.Propagate(env.Ctx, subdir, 200)
				Expect(err).ToNot(HaveOccurred())

				_, err = env.CreateTestFile("file1", "", dir.ID, dir.SpaceID, 1)
				Expect(err).ToNot(HaveOccurred())

				dir, err := env.Lookup.NodeFromID(env.Ctx, &provider.ResourceId{
					StorageId: dir.SpaceID,
					SpaceId:   dir.SpaceID,
					OpaqueId:  dir.ID,
				})
				Expect(err).ToNot(HaveOccurred())
				size, err := dir.GetTreeSize(env.Ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(size).To(Equal(uint64(201)))
			})

			It("stops at nodes with no propagation flag", func() {
				subdir, err := env.CreateTestDir("testdir/200bytes", &provider.Reference{ResourceId: env.SpaceRootRes})
				Expect(err).ToNot(HaveOccurred())
				err = subdir.SetTreeSize(env.Ctx, uint64(200))
				Expect(err).ToNot(HaveOccurred())
				err = env.Tree.Propagate(env.Ctx, subdir, 200)
				Expect(err).ToNot(HaveOccurred())

				dir, err := env.Lookup.NodeFromID(env.Ctx, &provider.ResourceId{
					StorageId: dir.SpaceID,
					SpaceId:   dir.SpaceID,
					OpaqueId:  dir.ID,
				})
				Expect(err).ToNot(HaveOccurred())
				size, err := dir.GetTreeSize(env.Ctx)
				Expect(size).To(Equal(uint64(200)))
				Expect(err).ToNot(HaveOccurred())

				stopdir, err := env.CreateTestDir("testdir/stophere", &provider.Reference{ResourceId: env.SpaceRootRes})
				Expect(err).ToNot(HaveOccurred())
				err = stopdir.SetXattrString(env.Ctx, prefixes.PropagationAttr, "0")
				Expect(err).ToNot(HaveOccurred())
				otherdir, err := env.CreateTestDir("testdir/stophere/lotsofbytes", &provider.Reference{ResourceId: env.SpaceRootRes})
				Expect(err).ToNot(HaveOccurred())
				err = otherdir.SetTreeSize(env.Ctx, uint64(100000))
				Expect(err).ToNot(HaveOccurred())
				err = env.Tree.Propagate(env.Ctx, otherdir, 100000)
				Expect(err).ToNot(HaveOccurred())

				dir, err = env.Lookup.NodeFromID(env.Ctx, &provider.ResourceId{
					StorageId: dir.SpaceID,
					SpaceId:   dir.SpaceID,
					OpaqueId:  dir.ID,
				})
				Expect(err).ToNot(HaveOccurred())
				size, err = dir.GetTreeSize(env.Ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(size).To(Equal(uint64(200)))
			})
		})
	})

	DescribeTable("ReadSpaceAndNodeFromIndexLink",
		func(link string, expectSpace string, expectedNode string, shouldErr bool) {
			space, node, err := tree.ReadSpaceAndNodeFromIndexLink(link)
			if shouldErr {
				Expect(err).To(HaveOccurred())
			} else {
				Expect(err).ToNot(HaveOccurred())
			}
			Expect(space).To(Equal(expectSpace))
			Expect(node).To(Equal(expectedNode))
		},

		Entry("invalid number of slashes", "../../../spaces/sp_ace-id/nodes/sh/or/tn/od/eid", "", "", true),
		Entry("does not contain spaces", "../../../spac_s/sp/ace-id/nodes/sh/or/tn/od/eid", "", "", true),
		Entry("does not contain nodes", "../../../spaces/sp/ace-id/nod_s/sh/or/tn/od/eid", "", "", true),
		Entry("does not start with ..", "_./../../spaces/sp/ace-id/nodes/sh/or/tn/od/eid", "", "", true),
		Entry("does not start with ../..", "../_./../spaces/sp/ace-id/nodes/sh/or/tn/od/eid", "", "", true),
		Entry("does not start with ../../..", "../_./../spaces/sp/ace-id/nodes/sh/or/tn/od/eid", "", "", true),
		Entry("invalid", "../../../spaces/space-id/nodes/sh/or/tn/od/eid", "", "", true),
		Entry("uuid", "../../../spaces/4c/510ada-c86b-4815-8820-42cdf82c3d51/nodes/4c/51/0a/da/-c86b-4815-8820-42cdf82c3d51", "4c510ada-c86b-4815-8820-42cdf82c3d51", "4c510ada-c86b-4815-8820-42cdf82c3d51", false),
		Entry("uuid", "../../../spaces/4c/510ada-c86b-4815-8820-42cdf82c3d51/nodes/4c/51/0a/da/-c86b-4815-8820-42cdf82c3d51.T.2022-02-24T12:35:18.196484592Z", "4c510ada-c86b-4815-8820-42cdf82c3d51", "4c510ada-c86b-4815-8820-42cdf82c3d51.T.2022-02-24T12:35:18.196484592Z", false),
		Entry("short", "../../../spaces/sp/ace-id/nodes/sh/or/tn/od/eid", "space-id", "shortnodeid", false),
	)

	Describe("ListFolder", func() {
		It("lists simple folder", func() {
			testdir := "/testdir"
			// Create testdir first
			parentRef := &provider.Reference{
				ResourceId: env.SpaceRootRes,
				Path:       testdir,
			}
			parentNode, err := env.CreateTestDir("testdir", parentRef)
			Expect(err).ToNot(HaveOccurred())

			fileName := "file1.txt"
			fileNode := node.New(parentNode.SpaceID, "", parentNode.ID, fileName, 0, "", provider.ResourceType_RESOURCE_TYPE_FILE, nil, env.Lookup)
			fileNode.SpaceRoot = parentNode.SpaceRoot
			Expect(env.Tree.TouchFile(env.Ctx, fileNode, false, "")).To(Succeed())

			// Wait for the node to be indexed
			Eventually(func(g Gomega) {
				n, err := env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       testdir + "/" + fileName,
				})
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(n).ToNot(BeNil())
				g.Expect(n.Type(env.Ctx)).To(Equal(provider.ResourceType_RESOURCE_TYPE_FILE))
			}).Should(Succeed())

			children, err := env.Tree.ListFolder(env.Ctx, parentNode)
			Expect(err).ToNot(HaveOccurred())
			// Should contain at least the file we created
			var found bool
			for _, child := range children {
				if child.Name == fileName {
					found = true
					Expect(child.Type(env.Ctx)).To(Equal(provider.ResourceType_RESOURCE_TYPE_FILE))
				}
			}
			Expect(found).To(BeTrue())
		})

		It("handles child error", func() {
			testdir := "/testdir2"
			// Create testdir2 first
			parentRef := &provider.Reference{
				ResourceId: env.SpaceRootRes,
				Path:       testdir,
			}
			parentNode, err := env.CreateTestDir("testdir2", parentRef)
			Expect(err).ToNot(HaveOccurred())

			// Create a valid file
			fileName := "file1.txt"
			fileNode := node.New(parentNode.SpaceID, "", parentNode.ID, fileName, 0, "", provider.ResourceType_RESOURCE_TYPE_FILE, nil, env.Lookup)
			fileNode.SpaceRoot = parentNode.SpaceRoot
			Expect(env.Tree.TouchFile(env.Ctx, fileNode, false, "")).To(Succeed())

			// Wait for the node to be indexed
			Eventually(func(g Gomega) {
				n, err := env.Lookup.NodeFromResource(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       testdir + "/" + fileName,
				})
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(n).ToNot(BeNil())
				g.Expect(n.Type(env.Ctx)).To(Equal(provider.ResourceType_RESOURCE_TYPE_FILE))
			}).Should(Succeed())

			// Create a broken file by creating a node with missing metadata
			brokenFileName := "brokenfile.txt"
			brokenFileNode := node.New(parentNode.SpaceID, uuid.New().String(), parentNode.ID, brokenFileName, 0, "", provider.ResourceType_RESOURCE_TYPE_FILE, nil, env.Lookup)
			brokenFileNode.SpaceRoot = parentNode.SpaceRoot

			// 1. Create the node directory
			brokenNodeDir := brokenFileNode.InternalPath()
			err = os.MkdirAll(brokenNodeDir, 0700)
			Expect(err).ToNot(HaveOccurred())

			// 2. Set incomplete xattrs (missing ParentID)
			attribs := node.Attributes{}
			attribs.SetString(prefixes.NameAttr, brokenFileNode.Name)
			attribs.SetInt64(prefixes.TypeAttr, int64(brokenFileNode.Type(env.Ctx)))
			err = brokenFileNode.SetXattrsWithContext(env.Ctx, attribs, true)
			Expect(err).ToNot(HaveOccurred())

			// 3. Create the symlink in the parent directory
			symlinkTarget := filepath.Join("../../../../../", lookup.Pathify(brokenFileNode.ID, 4, 2))
			symlinkPath := filepath.Join(parentNode.InternalPath(), brokenFileName)
			err = os.Symlink(symlinkTarget, symlinkPath)
			Expect(err).ToNot(HaveOccurred())

			// Verify the broken node returns error on ReadNode
			n, err := node.ReadNode(env.Ctx, env.Lookup, parentNode.SpaceID, brokenFileNode.ID, false, parentNode.SpaceRoot, true)
			Expect(err).To(HaveOccurred())
			Expect(n).To(BeNil())

			// ListFolder should not return an error for whole folder when it encounters the broken node
			d, err := env.Tree.ListFolder(env.Ctx, parentNode)
			Expect(err).ToNot(HaveOccurred())
			Expect(d).To(Not(BeNil()))
		})
	})
})
