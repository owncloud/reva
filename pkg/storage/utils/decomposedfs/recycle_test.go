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

package decomposedfs_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"

	userpb "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/owncloud/reva/v2/pkg/conversions"
	ctxpkg "github.com/owncloud/reva/v2/pkg/ctx"
	"github.com/owncloud/reva/v2/pkg/errtypes"
	"github.com/owncloud/reva/v2/pkg/storage/fs/s3ng/blobstore"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/node"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/permissions/mocks"
	helpers "github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/testhelpers"
	"github.com/stretchr/testify/mock"
)

var _ = Describe("Recycle", func() {
	var (
		env       *helpers.TestEnv
		projectID *provider.ResourceId
	)

	BeforeEach(func() {
		var err error
		env, err = helpers.NewTestEnv(nil)
		Expect(err).ToNot(HaveOccurred())
	})

	Context("with sufficient permissions", func() {
		When("a user deletes files from the same space", func() {

			BeforeEach(func() {
				// in this scenario user "25b69780-5f39-43be-a7ac-a9b9e9fe4230" has this permissions:
				registerPermissions(env.Permissions, "25b69780-5f39-43be-a7ac-a9b9e9fe4230", &provider.ResourcePermissions{
					InitiateFileUpload: true,
					Delete:             true,
					ListRecycle:        true,
					PurgeRecycle:       true,
					RestoreRecycleItem: true,
					GetQuota:           true,
				})
			})

			JustBeforeEach(func() {
				_, err := env.Fs.Delete(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "/dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())

				_, err = env.Fs.Delete(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "/dir1/subdir1",
				})
				Expect(err).ToNot(HaveOccurred())
			})

			It("they are stored in the same trashbin", func() {
				items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(2))
			})

			It("they do not count towards the quota anymore", func() {
				_, used, _, err := env.Fs.GetQuota(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes})
				Expect(err).ToNot(HaveOccurred())
				Expect(used).To(Equal(uint64(0)))
			})

			It("they can be permanently deleted by this user", func() {
				// mock call to blobstore
				env.Blobstore.On("Delete", mock.Anything).Return(nil).Times(2)

				items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(2))

				err = env.Fs.PurgeRecycleItem(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "")
				Expect(err).ToNot(HaveOccurred())

				err = env.Fs.PurgeRecycleItem(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, items[1].Key, "")
				Expect(err).ToNot(HaveOccurred())

				items, err = env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(0))
			})

			It("they can be restored", func() {
				env.Blobstore.On("Delete", mock.Anything).Return(nil).Times(2)

				items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(2))

				_, err = env.Fs.RestoreRecycleItem(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "", nil)
				Expect(err).ToNot(HaveOccurred())

				items, err = env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(1))
			})

			It("restoring an already restored item returns not found", func() {
				env.Blobstore.On("Delete", mock.Anything).Return(nil).Times(2)

				items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(2))

				_, err = env.Fs.RestoreRecycleItem(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "", nil)
				Expect(err).ToNot(HaveOccurred())

				_, err = env.Fs.RestoreRecycleItem(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "", nil)
				Expect(err).To(HaveOccurred())
				_, ok := err.(errtypes.IsNotFound)
				Expect(ok).To(BeTrue(), "expected errtypes.NotFound, got %T: %v", err, err)
			})
		})

		When("two users delete files from the same space", func() {
			var ctx context.Context

			BeforeEach(func() {
				ctx = ctxpkg.ContextSetUser(context.Background(), &userpb.User{
					Id: &userpb.UserId{
						Idp:      "anotheridp",
						OpaqueId: "anotheruserid",
						Type:     userpb.UserType_USER_TYPE_PRIMARY,
					},
					Username: "anotherusername",
				})

				// in this scenario user "25b69780-5f39-43be-a7ac-a9b9e9fe4230" has this permissions:
				registerPermissions(env.Permissions, "25b69780-5f39-43be-a7ac-a9b9e9fe4230", &provider.ResourcePermissions{
					InitiateFileUpload: true,
					Delete:             true,
					ListRecycle:        true,
					PurgeRecycle:       true,
					RestoreRecycleItem: true,
				})

				// and user "anotheruserid" has the same permissions:
				registerPermissions(env.Permissions, "anotheruserid", &provider.ResourcePermissions{
					InitiateFileUpload: true,
					Delete:             true,
					ListRecycle:        true,
					PurgeRecycle:       true,
					RestoreRecycleItem: true,
				})
			})

			JustBeforeEach(func() {
				_, err := env.Fs.Delete(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "/dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())

				_, err = env.Fs.Delete(ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "/dir1/subdir1",
				})
				Expect(err).ToNot(HaveOccurred())

			})

			It("they are stored in the same trashbin (for both users)", func() {
				itemsA, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(itemsA)).To(Equal(2))
				itemsB, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(itemsB)).To(Equal(2))
				Expect(itemsA).To(ConsistOf(itemsB))
			})

			It("they can be permanently deleted by the other user", func() {
				env.Blobstore.On("Delete", mock.Anything).Return(nil).Times(2)

				items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(2))

				// pick correct ctx
				var ctx1, ctx2 context.Context
				switch items[0].Type {
				case provider.ResourceType_RESOURCE_TYPE_FILE:
					ctx1 = env.Ctx
					ctx2 = ctx
				case provider.ResourceType_RESOURCE_TYPE_CONTAINER:
					ctx1 = ctx
					ctx2 = env.Ctx
				}

				err = env.Fs.PurgeRecycleItem(ctx1, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "")
				Expect(err).ToNot(HaveOccurred())

				err = env.Fs.PurgeRecycleItem(ctx2, &provider.Reference{ResourceId: env.SpaceRootRes}, items[1].Key, "")
				Expect(err).ToNot(HaveOccurred())

				items, err = env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(0))
			})

			It("they can be restored by the other user", func() {
				env.Blobstore.On("Delete", mock.Anything).Return(nil).Times(2)

				items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(2))

				// pick correct ctx
				var ctx1, ctx2 context.Context
				switch items[0].Type {
				case provider.ResourceType_RESOURCE_TYPE_FILE:
					ctx1 = env.Ctx
					ctx2 = ctx
				case provider.ResourceType_RESOURCE_TYPE_CONTAINER:
					ctx1 = ctx
					ctx2 = env.Ctx
				}

				_, err = env.Fs.RestoreRecycleItem(ctx1, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "", nil)
				Expect(err).ToNot(HaveOccurred())

				_, err = env.Fs.RestoreRecycleItem(ctx2, &provider.Reference{ResourceId: env.SpaceRootRes}, items[1].Key, "", nil)
				Expect(err).ToNot(HaveOccurred())

				items, err = env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(0))
			})
		})

		When("a user deletes files from different spaces", func() {
			BeforeEach(func() {
				var err error
				projectID, err = env.CreateTestStorageSpace("project", &provider.Quota{QuotaMaxBytes: 2000})
				Expect(err).ToNot(HaveOccurred())
				Expect(projectID).ToNot(BeNil())

				// in this scenario user "25b69780-5f39-43be-a7ac-a9b9e9fe4230" has this permissions:
				registerPermissions(env.Permissions, "25b69780-5f39-43be-a7ac-a9b9e9fe4230", &provider.ResourcePermissions{
					Stat:               true,
					InitiateFileUpload: true,
					Delete:             true,
					ListRecycle:        true,
					PurgeRecycle:       true,
					RestoreRecycleItem: true,
					GetQuota:           true,
				})
			})

			JustBeforeEach(func() {
				_, err := env.Fs.Delete(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "/dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())

				_, err = env.Fs.Delete(env.Ctx, &provider.Reference{
					ResourceId: projectID,
					Path:       "/dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())
			})

			It("they are stored in different trashbins", func() {
				items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(1))
				recycled1 := items[0]

				items, err = env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: projectID}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(1))
				recycled2 := items[0]

				Expect(recycled1).ToNot(Equal(recycled2))
			})

			It("they can excess the spaces quota if restored", func() {
				items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: projectID}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(1))

				// use up 2000 byte quota
				_, err = env.CreateTestFile("largefile", "largefile-blobid", projectID.OpaqueId, projectID.SpaceId, 2000)
				Expect(err).ToNot(HaveOccurred())

				_, err = env.Fs.RestoreRecycleItem(env.Ctx, &provider.Reference{ResourceId: projectID}, items[0].Key, "", nil)
				Expect(err).ToNot(HaveOccurred())

				max, used, remaining, err := env.Fs.GetQuota(env.Ctx, &provider.Reference{ResourceId: projectID})
				Expect(err).ToNot(HaveOccurred())
				Expect(max).To(Equal(uint64(2000)))
				Expect(used).To(Equal(uint64(3234)))
				Expect(remaining).To(Equal(uint64(0)))
			})

		})

		When("the blob store answers 404 NoSuchKey for a missing blob", func() {
			var (
				s3  *gcsLikeS3
				srv *httptest.Server
			)

			BeforeEach(func() {
				registerPermissions(env.Permissions, "25b69780-5f39-43be-a7ac-a9b9e9fe4230", &provider.ResourcePermissions{
					CreateContainer:    true,
					Delete:             true,
					ListContainer:      true,
					ListRecycle:        true,
					PurgeRecycle:       true,
					RestoreRecycleItem: true,
					Stat:               true,
				})
				s3 = &gcsLikeS3{keys: map[string]bool{}}
				srv = httptest.NewServer(s3)
			})

			AfterEach(func() {
				srv.Close()
				env.Cleanup()
			})

			It("purges a trashed folder completely even though one of its blobs is already gone", func() {
				bs, err := blobstore.New(srv.URL, "us-east-1", "bucket", "key", "secret", blobstore.Options{})
				Expect(err).ToNot(HaveOccurred())
				// route the tree's blob deletes through the real s3ng blobstore
				env.Blobstore.On("Delete", mock.Anything).Return(func(n *node.Node) error { return bs.Delete(n) })

				// /archive/<5 subfolders>/<4 files each>; every file has a blob in the store except one
				folder, err := env.CreateTestDir("/archive", &provider.Reference{ResourceId: env.SpaceRootRes})
				Expect(err).ToNot(HaveOccurred())
				var files []*node.Node
				for i := 0; i < 5; i++ {
					sub, err := env.CreateTestDir(fmt.Sprintf("/archive/sub%d", i), &provider.Reference{ResourceId: env.SpaceRootRes})
					Expect(err).ToNot(HaveOccurred())
					for j := 0; j < 4; j++ {
						f, err := env.CreateTestFile(fmt.Sprintf("file%d", j), fmt.Sprintf("0000%d%d00-0000-0000-0000-000000000000", i, j), sub.ID, sub.SpaceID, 1)
						Expect(err).ToNot(HaveOccurred())
						files = append(files, f)
						s3.keys[bs.Path(f)] = true
					}
				}
				// one blob went missing earlier (an interrupted upload, a lost revision, ...)
				delete(s3.keys, bs.Path(files[len(files)/2]))

				_, err = env.Fs.Delete(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes, Path: "/archive"})
				Expect(err).ToNot(HaveOccurred())

				items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(items).To(HaveLen(1))

				err = env.Fs.PurgeRecycleItem(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "")
				Expect(err).ToNot(HaveOccurred())

				items, err = env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(items).To(BeEmpty(), "a failed purge leaves a hollow folder in the trash that can be restored")

				Expect(s3.keys).To(BeEmpty(), "every existing blob is deleted")
				for _, f := range files {
					_, err := os.Stat(f.InternalPath())
					Expect(os.IsNotExist(err)).To(BeTrue(), "node %s should be gone", filepath.Base(f.InternalPath()))
				}
				_, err = os.Stat(folder.InternalPath())
				Expect(os.IsNotExist(err)).To(BeTrue())
			})
		})

		When("the blob store fails part-way through a purge", func() {
			BeforeEach(func() {
				registerPermissions(env.Permissions, "25b69780-5f39-43be-a7ac-a9b9e9fe4230", &provider.ResourcePermissions{
					CreateContainer:    true,
					Delete:             true,
					ListContainer:      true,
					ListRecycle:        true,
					PurgeRecycle:       true,
					RestoreRecycleItem: true,
					Stat:               true,
				})
			})

			AfterEach(func() {
				env.Cleanup()
			})

			It("leaves every remaining node whole, and a retried purge finishes the job", func() {
				var (
					mu       sync.Mutex
					blobs    = map[string]bool{}
					deletes  int
					failFrom = 7 // the 7th and every later delete fails, as in a store outage
				)
				env.Blobstore.On("Delete", mock.Anything).Return(func(n *node.Node) error {
					mu.Lock()
					defer mu.Unlock()
					deletes++
					if failFrom > 0 && deletes >= failFrom {
						return errors.New("store unavailable")
					}
					delete(blobs, n.BlobID)
					return nil
				})

				// /archive/<4 subfolders>/<5 files each>
				_, err := env.CreateTestDir("/archive", &provider.Reference{ResourceId: env.SpaceRootRes})
				Expect(err).ToNot(HaveOccurred())
				var files []*node.Node
				for i := 0; i < 4; i++ {
					sub, err := env.CreateTestDir(fmt.Sprintf("/archive/sub%d", i), &provider.Reference{ResourceId: env.SpaceRootRes})
					Expect(err).ToNot(HaveOccurred())
					for j := 0; j < 5; j++ {
						f, err := env.CreateTestFile(fmt.Sprintf("file%d", j), fmt.Sprintf("0000%d%d00-0000-0000-0000-000000000000", i, j), sub.ID, sub.SpaceID, 1)
						Expect(err).ToNot(HaveOccurred())
						files = append(files, f)
						blobs[f.BlobID] = true
					}
				}

				_, err = env.Fs.Delete(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes, Path: "/archive"})
				Expect(err).ToNot(HaveOccurred())
				items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(items).To(HaveLen(1))
				key := items[0].Key

				// First purge: fails part-way.
				err = env.Fs.PurgeRecycleItem(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, key, "")
				Expect(err).To(HaveOccurred())

				items, err = env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(items).To(HaveLen(1), "a failed purge keeps the item in the trash so it can be retried")

				// Every file is either gone with its blob, or still there with its blob: none is half-deleted.
				gone, kept := 0, 0
				for _, f := range files {
					_, statErr := os.Stat(f.InternalPath())
					switch {
					case os.IsNotExist(statErr):
						Expect(blobs).ToNot(HaveKey(f.BlobID), "a removed node's blob is deleted")
						gone++
					case statErr == nil:
						Expect(blobs).To(HaveKey(f.BlobID), "a remaining node still has its blob")
						kept++
					default:
						Fail(statErr.Error())
					}
				}
				Expect(gone).To(BeNumerically(">", 0))
				Expect(kept).To(BeNumerically(">", 0))

				// No folder left behind lists a child that no longer exists.
				danglingLinks := 0
				Expect(filepath.Walk(env.Root, func(p string, info os.FileInfo, err error) error {
					if err != nil || info.Mode()&os.ModeSymlink == 0 {
						return nil
					}
					if _, err := os.Stat(p); os.IsNotExist(err) {
						danglingLinks++
					}
					return nil
				})).To(Succeed())
				Expect(danglingLinks).To(BeZero(), "no name link points at a purged node")

				// Retry with the store back: the purge completes.
				mu.Lock()
				failFrom = 0
				mu.Unlock()
				err = env.Fs.PurgeRecycleItem(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, key, "")
				Expect(err).ToNot(HaveOccurred())

				items, err = env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(items).To(BeEmpty())
				Expect(blobs).To(BeEmpty())
				for _, f := range files {
					_, err := os.Stat(f.InternalPath())
					Expect(os.IsNotExist(err)).To(BeTrue(), "node %s should be gone", filepath.Base(f.InternalPath()))
				}
			})
		})
	})
	Context("with insufficient permissions", func() {
		When("a user who can only read from a drive", func() {
			var ctx context.Context
			BeforeEach(func() {
				ctx = ctxpkg.ContextSetUser(context.Background(), &userpb.User{
					Id: &userpb.UserId{
						Idp:      "readidp",
						OpaqueId: "readuserid",
						Type:     userpb.UserType_USER_TYPE_PRIMARY,
					},
					Username: "readusername",
				})

				// in this scenario user "25b69780-5f39-43be-a7ac-a9b9e9fe4230" has this permissions:
				registerPermissions(env.Permissions, "25b69780-5f39-43be-a7ac-a9b9e9fe4230", &provider.ResourcePermissions{
					Stat:               true,
					Delete:             true,
					ListRecycle:        true,
					PurgeRecycle:       true,
					RestoreRecycleItem: true,
					InitiateFileUpload: true,
				})

				// and user "readuserid" has this permissions:
				registerPermissions(env.Permissions, "readuserid", &provider.ResourcePermissions{
					Stat:        true,
					ListRecycle: true,
				})
			})

			It("can list the trashbin", func() {
				_, err := env.Fs.Delete(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "/dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())

				items, err := env.Fs.ListRecycle(ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(1))
			})

			It("cannot delete files", func() {
				_, err := env.Fs.Delete(ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "/dir1/file1",
				})
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("permission denied"))

				items, err := env.Fs.ListRecycle(ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(0))
			})

			It("cannot purge files from trashbin", func() {
				_, err := env.Fs.Delete(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "/dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())

				items, err := env.Fs.ListRecycle(ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(1))

				err = env.Fs.PurgeRecycleItem(ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "")
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("permission denied"))
			})

			It("cannot restore files from trashbin", func() {
				_, err := env.Fs.Delete(env.Ctx, &provider.Reference{
					ResourceId: env.SpaceRootRes,
					Path:       "/dir1/file1",
				})
				Expect(err).ToNot(HaveOccurred())

				items, err := env.Fs.ListRecycle(ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
				Expect(err).ToNot(HaveOccurred())
				Expect(len(items)).To(Equal(1))

				_, err = env.Fs.RestoreRecycleItem(ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "", nil)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("permission denied"))
			})
		})
	})

	When("a user who cannot read from a drive", func() {
		var ctx context.Context
		BeforeEach(func() {
			ctx = ctxpkg.ContextSetUser(context.Background(), &userpb.User{
				Id: &userpb.UserId{
					Idp:      "maliciousidp",
					OpaqueId: "h-a-c-k-er",
					Type:     userpb.UserType_USER_TYPE_PRIMARY,
				},
				Username: "mrhacker",
			})

			// in this scenario user "userid" has this permissions:
			registerPermissions(env.Permissions, "25b69780-5f39-43be-a7ac-a9b9e9fe4230", &provider.ResourcePermissions{
				Stat:               true,
				Delete:             true,
				ListRecycle:        true,
				PurgeRecycle:       true,
				RestoreRecycleItem: true,
				InitiateFileUpload: true,
			})

			// and user "hacker" has no permissions:
			registerPermissions(env.Permissions, "h-a-c-k-er", &provider.ResourcePermissions{})
		})

		It("cannot delete, list, purge or restore", func() {
			_, err := env.Fs.Delete(ctx, &provider.Reference{
				ResourceId: env.SpaceRootRes,
				Path:       "/dir1/file1",
			})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not found"))

			_, err = env.Fs.Delete(env.Ctx, &provider.Reference{
				ResourceId: env.SpaceRootRes,
				Path:       "/dir1/file1",
			})
			Expect(err).ToNot(HaveOccurred())

			_, err = env.Fs.ListRecycle(ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not found"))

			items, err := env.Fs.ListRecycle(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, "", "")
			Expect(err).ToNot(HaveOccurred())
			Expect(len(items)).To(Equal(1))

			err = env.Fs.PurgeRecycleItem(ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not found"))

			_, err = env.Fs.RestoreRecycleItem(ctx, &provider.Reference{ResourceId: env.SpaceRootRes}, items[0].Key, "", nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not found"))
		})
	})

	When("a space viewer lists the trash bin", func() {
		const viewerID = "viewerid"
		var viewerCtx context.Context

		// addViewer stores a space member grant for the viewer the same way the web UI does
		addViewer := func(perms *provider.ResourcePermissions) {
			err := env.Fs.AddGrant(env.Ctx, &provider.Reference{ResourceId: projectID}, &provider.Grant{
				Grantee: &provider.Grantee{
					Type: provider.GranteeType_GRANTEE_TYPE_USER,
					Id:   &provider.Grantee_UserId{UserId: &userpb.UserId{OpaqueId: viewerID}},
				},
				Permissions: perms,
			})
			Expect(err).ToNot(HaveOccurred())
		}

		BeforeEach(func() {
			var err error
			projectID, err = env.CreateTestStorageSpace("project", nil)
			Expect(err).ToNot(HaveOccurred())

			// the owner may delete files and add members
			registerPermissions(env.Permissions, "25b69780-5f39-43be-a7ac-a9b9e9fe4230", &provider.ResourcePermissions{
				Stat:               true,
				AddGrant:           true,
				Delete:             true,
				ListRecycle:        true,
				RestoreRecycleItem: true,
				PurgeRecycle:       true,
			})

			// the viewer's permissions are assembled by the real permission code
			// from the grant stored on the space root
			realPermissions := node.NewPermissions(env.Lookup)
			isViewer := mock.MatchedBy(func(ctx context.Context) bool {
				return ctxpkg.ContextMustGetUser(ctx).GetId().GetOpaqueId() == viewerID
			})
			env.Permissions.On("AssemblePermissions", isViewer, mock.Anything).Return(realPermissions.AssemblePermissions)
			env.Permissions.On("AssembleTrashPermissions", isViewer, mock.Anything).Return(realPermissions.AssembleTrashPermissions)

			viewerCtx = ctxpkg.ContextSetUser(context.Background(), &userpb.User{
				Id: &userpb.UserId{
					Idp:      "viewidp",
					OpaqueId: viewerID,
					Type:     userpb.UserType_USER_TYPE_PRIMARY,
				},
				Username: "viewer",
			})

			_, err = env.Fs.Delete(env.Ctx, &provider.Reference{ResourceId: projectID, Path: "/dir1/file1"})
			Expect(err).ToNot(HaveOccurred())
		})

		It("is denied", func() {
			addViewer(conversions.NewSpaceViewerRole().CS3ResourcePermissions())

			_, err := env.Fs.ListRecycle(viewerCtx, &provider.Reference{ResourceId: projectID}, "", "")
			Expect(err).To(HaveOccurred())
			Expect(err).To(BeAssignableToTypeOf(errtypes.PermissionDenied("")))
		})

		It("is allowed with a grant stored before the role lost the trash bin access", func() {
			oldViewer := conversions.NewSpaceViewerRole().CS3ResourcePermissions()
			oldViewer.ListRecycle = true
			addViewer(oldViewer)

			items, err := env.Fs.ListRecycle(viewerCtx, &provider.Reference{ResourceId: projectID}, "", "")
			Expect(err).ToNot(HaveOccurred())
			Expect(items).To(HaveLen(1))
		})
	})
})

func registerPermissions(m *mocks.PermissionsChecker, uid string, exp *provider.ResourcePermissions) {
	p := &provider.ResourcePermissions{}
	if exp != nil {
		p = exp
	}
	m.On("AssemblePermissions",
		mock.MatchedBy(func(ctx context.Context) bool {
			return uid == "" || ctxpkg.ContextMustGetUser(ctx).Id.OpaqueId == uid
		}),
		mock.Anything,
	).Return(p, nil)
	m.On("AssembleTrashPermissions",
		mock.MatchedBy(func(ctx context.Context) bool {
			return uid == "" || ctxpkg.ContextMustGetUser(ctx).Id.OpaqueId == uid
		}),
		mock.Anything,
	).Return(p, nil)
}

// gcsLikeS3 is a minimal S3 endpoint that answers DELETE the way Google Cloud Storage's
// S3 interoperability API does: 204 for an existing key, 404 NoSuchKey for a missing one
// (AWS S3 answers 204 for both).
type gcsLikeS3 struct {
	mu   sync.Mutex
	keys map[string]bool
}

func (s *gcsLikeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	w.Header().Set("Content-Type", "application/xml")
	switch r.Method {
	case http.MethodDelete:
		if !s.keys[key] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>`)
			return
		}
		delete(s.keys, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}
