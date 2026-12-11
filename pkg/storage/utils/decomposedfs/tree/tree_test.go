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
	"context"
	"os"
	"path"
	"path/filepath"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/google/uuid"
	"github.com/owncloud/reva/v2/pkg/errtypes"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/lookup"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/metadata/prefixes"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/node"
	helpers "github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/testhelpers"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/tree"
	"github.com/stretchr/testify/mock"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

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
				Expect(os.WriteFile(revisionPath, []byte{}, 0600)).To(Succeed())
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

	Describe("InitNewNode", func() {
		It("marks the node as processing before returning, closing the window where a concurrent reader could see it as not-processing", func() {
			parentRef := &provider.Reference{
				ResourceId: env.SpaceRootRes,
				Path:       "/initnewnodetestdir",
			}
			parentNode, err := env.CreateTestDir("initnewnodetestdir", parentRef)
			Expect(err).ToNot(HaveOccurred())

			fileNode := node.New(parentNode.SpaceID, uuid.New().String(), parentNode.ID, "newfile", 0, "", provider.ResourceType_RESOURCE_TYPE_FILE, nil, env.Lookup)
			fileNode.SpaceRoot = parentNode.SpaceRoot

			unlock, err := t.InitNewNode(env.Ctx, fileNode, 0)
			Expect(err).ToNot(HaveOccurred())
			defer func() { _ = unlock() }()

			Expect(fileNode.IsProcessing(env.Ctx)).To(BeTrue(), "InitNewNode must set the processing xattr before returning")
		})

		It("returns a typed AlreadyExists instead of a raw OS error when two writers race to create the same new node", func() {
			parentRef := &provider.Reference{
				ResourceId: env.SpaceRootRes,
				Path:       "/initnewnoderacetestdir",
			}
			parentNode, err := env.CreateTestDir("initnewnoderacetestdir", parentRef)
			Expect(err).ToNot(HaveOccurred())

			// same parent, same generated ID, same name -- the exact collision a
			// second writer hits when it loses the race to create the node first.
			nodeID := uuid.New().String()
			winner := node.New(parentNode.SpaceID, nodeID, parentNode.ID, "newfile", 0, "", provider.ResourceType_RESOURCE_TYPE_FILE, nil, env.Lookup)
			winner.SpaceRoot = parentNode.SpaceRoot

			unlock, err := t.InitNewNode(env.Ctx, winner, 0)
			Expect(err).ToNot(HaveOccurred(), "the first writer to create the node must succeed")
			Expect(unlock()).To(Succeed())

			loser := node.New(parentNode.SpaceID, nodeID, parentNode.ID, "newfile", 0, "", provider.ResourceType_RESOURCE_TYPE_FILE, nil, env.Lookup)
			loser.SpaceRoot = parentNode.SpaceRoot

			loserUnlock, err := t.InitNewNode(env.Ctx, loser, 0)
			if loserUnlock != nil {
				defer func() { _ = loserUnlock() }()
			}
			Expect(err).To(HaveOccurred())
			_, ok := err.(errtypes.IsAlreadyExists)
			Expect(ok).To(BeTrue(), "expected errtypes.AlreadyExists, got %T: %v", err, err)
		})

		// OCISDEV-1658: a failed create must not leave the node file and its metadata behind.
		// The messagepack backend writes the processing status to a .mpk file.
		Context("with the messagepack metadata backend", func() {
			var (
				parentNode *node.Node
				newNode    func() *node.Node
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
				parentNode, err = env.CreateTestDir("initnewnodecleanupdir", &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "/initnewnodecleanupdir",
				})
				Expect(err).ToNot(HaveOccurred())

				newNode = func() *node.Node {
					nn := node.New(parentNode.SpaceID, uuid.New().String(), parentNode.ID, "newfile", 0, "", provider.ResourceType_RESOURCE_TYPE_FILE, nil, env.Lookup)
					nn.SpaceRoot = parentNode.SpaceRoot
					return nn
				}
			})

			expectNoFilesOf := func(nn *node.Node) {
				leftovers, err := filepath.Glob(nn.InternalPath() + "*")
				Expect(err).ToNot(HaveOccurred())
				Expect(leftovers).To(BeEmpty())
			}

			Context("when another upload took the name", func() {
				It("removes its own node files and keeps the link of the other upload", func() {
					winner := newNode()
					unlock, err := t.InitNewNode(env.Ctx, winner, 0)
					Expect(err).ToNot(HaveOccurred())
					Expect(unlock()).To(Succeed())

					loser := newNode()
					_, err = t.InitNewNode(env.Ctx, loser, 0)
					Expect(err).To(BeAssignableToTypeOf(errtypes.AlreadyExists("")))

					expectNoFilesOf(loser)
					Expect(winner.InternalPath()).To(BeAnExistingFile())
					target, err := os.Readlink(filepath.Join(winner.ParentPath(), winner.Name))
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

				It("removes its node files and links nothing", func() {
					nn := newNode()

					_, err := t.InitNewNode(env.Ctx, nn, 1)
					Expect(err).To(BeAssignableToTypeOf(errtypes.InsufficientStorage("")))

					expectNoFilesOf(nn)
					_, err = os.Lstat(filepath.Join(nn.ParentPath(), nn.Name))
					Expect(os.IsNotExist(err)).To(BeTrue())
				})
			})
		})
	})
})
