package decomposedfs_test

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/owncloud/reva/v2/pkg/errtypes"
	"github.com/owncloud/reva/v2/pkg/events"
	"github.com/owncloud/reva/v2/pkg/storage"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/metadata"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/metadata/prefixes"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/node"
	helpers "github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/testhelpers"
	"github.com/rogpeppe/go-internal/lockedfile"
	"github.com/stretchr/testify/mock"
)

// messagepack, so revision metadata is a file a test can corrupt or leave behind.
// No metadata cache: its keys are relative to the root, so two such envs in one
// process would share entries.
var messagepackConfig = map[string]interface{}{
	"metadata_backend":  "messagepack",
	"filemetadatacache": map[string]interface{}{"cache_store": "noop"},
}

var _ = Describe("RollbackUpload", func() {
	var (
		env *helpers.TestEnv
		ref *provider.Reference
	)

	JustBeforeEach(func() {
		var err error
		env, err = helpers.NewTestEnv(nil)
		Expect(err).ToNot(HaveOccurred())

		env.Permissions.On("AssemblePermissions", mock.Anything, mock.Anything, mock.Anything).
			Return(&provider.ResourcePermissions{
				InitiateFileUpload:   true,
				InitiateFileDownload: true,
				Stat:                 true,
				ListFileVersions:     true,
				RestoreFileVersion:   true,
			}, nil)

		ref = &provider.Reference{
			ResourceId: env.SpaceRootRes,
			Path:       "/dir1/rollback-target.txt",
		}
	})

	AfterEach(func() {
		if env != nil {
			env.Cleanup()
		}
	})

	blobID := func() string {
		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		b, err := n.Xattr(env.Ctx, prefixes.BlobIDAttr)
		Expect(err).ToNot(HaveOccurred())
		return string(b)
	}

	dirSize := func() uint64 {
		info, err := env.Fs.GetMD(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes, Path: "/dir1"}, []string{}, []string{})
		Expect(err).ToNot(HaveOccurred())
		return info.Size
	}

	Context("versioning enabled, existing node, session owns node", func() {
		It("restores previous version, removes version file, reverts size propagation", func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())

			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-init", storage.UploadInfo{
				NodeExisted: false,
				Size:        10,
			})
			Expect(err).ToNot(HaveOccurred())

			parentInfoBefore, err := env.Fs.GetMD(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes, Path: "/dir1"}, []string{}, []string{})
			Expect(err).ToNot(HaveOccurred())
			sizeBefore := parentInfoBefore.Size

			result, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-overwrite", storage.UploadInfo{
				NodeExisted: true,
				Size:        30,
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(result.VersionCreated).To(BeTrue())
			Expect(result.SizeDiff).To(Equal(int64(20))) // 30 - 10

			revsBefore, err := env.Fs.ListRevisions(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			Expect(revsBefore).To(HaveLen(1))

			Expect(env.Fs.MarkProcessing(env.Ctx, ref, true, "session-overwrite")).To(Succeed())
			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-overwrite", storage.RollbackInfo{NodeExisted: true, SizeDiff: result.SizeDiff})).To(Succeed())

			revsAfter, err := env.Fs.ListRevisions(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			Expect(revsAfter).To(BeEmpty())

			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			blobID, err := n.Xattr(env.Ctx, prefixes.BlobIDAttr)
			Expect(err).ToNot(HaveOccurred())
			Expect(string(blobID)).To(Equal("session-init"))

			parentInfoAfter, err := env.Fs.GetMD(env.Ctx, &provider.Reference{ResourceId: env.SpaceRootRes, Path: "/dir1"}, []string{}, []string{})
			Expect(err).ToNot(HaveOccurred())
			Expect(parentInfoAfter.Size).To(Equal(sizeBefore))
		})
	})

	Context("session guard: another session owns the node", func() {
		It("is a no-op and does not touch the node", func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())

			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{
				NodeExisted: false,
				Size:        10,
			})
			Expect(err).ToNot(HaveOccurred())

			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{
				NodeExisted: true,
				Size:        20,
			})
			Expect(err).ToNot(HaveOccurred())

			Expect(env.Fs.MarkProcessing(env.Ctx, ref, true, "session-b")).To(Succeed())
			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-a", storage.RollbackInfo{NodeExisted: true, SizeDiff: 10})).To(Succeed())

			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			blobID, err := n.Xattr(env.Ctx, prefixes.BlobIDAttr)
			Expect(err).ToNot(HaveOccurred())
			Expect(string(blobID)).To(Equal("session-b"))
		})

		// session-b is still in postprocessing when session-c overwrites the node, so
		// session-c's revision references session-b's blob. When session-b's commit
		// then fails, rolling back session-c must not restore that missing blob.
		It("drops the revision referencing its blob, so a later rollback restores the last good version", func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())

			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
			Expect(err).ToNot(HaveOccurred())

			resB, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, true, "session-b")).To(Succeed())

			resC, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-c", storage.UploadInfo{NodeExisted: true, Size: 30})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, true, "session-c")).To(Succeed())

			dirSizeBefore := dirSize()

			// session-b's blob commit fails while session-c owns the node
			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", storage.RollbackInfo{NodeExisted: true, SizeDiff: resB.SizeDiff})).To(Succeed())

			revs, err := env.Fs.ListRevisions(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			Expect(revs).To(HaveLen(1))

			// session-c is then rejected by postprocessing
			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-c", storage.RollbackInfo{NodeExisted: true, SizeDiff: resC.SizeDiff})).To(Succeed())

			Expect(blobID()).To(Equal("session-a"))
			// both size changes are reverted: 30 -> 10
			Expect(dirSize()).To(Equal(dirSizeBefore - 20))
		})

		// Same as above, but session-c is rolled back first and restores session-b's
		// revision onto the node before session-b's commit fails.
		It("reverts the node when a later rollback restored its blob onto it", func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())

			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
			Expect(err).ToNot(HaveOccurred())

			resB, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, true, "session-b")).To(Succeed())

			resC, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-c", storage.UploadInfo{NodeExisted: true, Size: 30})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, true, "session-c")).To(Succeed())

			dirSizeBefore := dirSize()

			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-c", storage.RollbackInfo{NodeExisted: true, SizeDiff: resC.SizeDiff})).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-c")).To(Succeed())
			Expect(blobID()).To(Equal("session-b"))

			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", storage.RollbackInfo{NodeExisted: true, SizeDiff: resB.SizeDiff})).To(Succeed())

			Expect(blobID()).To(Equal("session-a"))
			Expect(dirSize()).To(Equal(dirSizeBefore - 20))
			revs, err := env.Fs.ListRevisions(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			Expect(revs).To(BeEmpty())
		})
	})

	Context("CommitUpload after the session was rolled back as superseded", func() {
		JustBeforeEach(func() {
			env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
		})

		commit := func(sessionID string) error {
			return env.Fs.CommitUpload(env.Ctx, ref, sessionID, storage.UploadSource{Body: io.NopCloser(strings.NewReader("0123456789")), Length: 10})
		}

		It("refuses to write a blob nothing references", func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())
			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
			Expect(err).ToNot(HaveOccurred())
			resB, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, true, "session-b")).To(Succeed())
			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-c", storage.UploadInfo{NodeExisted: true, Size: 30})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, true, "session-c")).To(Succeed())

			// session-b is aborted while session-c owns the node, then restarted
			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", storage.RollbackInfo{NodeExisted: true, SizeDiff: resB.SizeDiff})).To(Succeed())

			err = commit("session-b")
			Expect(err).To(HaveOccurred())
			_, aborted := err.(errtypes.IsAborted)
			Expect(aborted).To(BeTrue())
			env.Blobstore.AssertNotCalled(GinkgoT(), "UploadFromReader", mock.Anything, mock.Anything, mock.Anything)
		})

		It("still writes the blob of an upload a later upload captured in a revision", func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())
			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
			Expect(err).ToNot(HaveOccurred())
			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 10})
			Expect(err).ToNot(HaveOccurred())

			Expect(commit("session-a")).To(Succeed())
			Expect(commit("session-b")).To(Succeed())
			env.Blobstore.AssertNumberOfCalls(GinkgoT(), "UploadFromReader", 2)
		})
	})

	// Two uploads overlap: session-c overwrites the node while session-b is still in
	// postprocessing. Every combination of their outcomes, in both orders, must
	// leave the node on the last committed version, not processing, with the folder
	// size matching the file and no revision pointing at an unwritten blob. A late,
	// repeated rollback of either session must change nothing.
	Context("overlapping uploads, every outcome", func() {
		type outcome struct {
			commitB, commitC, cFirst bool
		}
		sizes := map[string]int64{"session-a": 10, "session-b": 20, "session-c": 30}

		JustBeforeEach(func() {
			env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
		})

		DescribeTable("ends on the last committed version",
			func(o outcome) {
				_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
				Expect(err).ToNot(HaveOccurred())
				_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: sizes["session-a"]})
				Expect(err).ToNot(HaveOccurred())
				Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-a", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: sizes["session-a"]})).To(Succeed())
				Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-a")).To(Succeed())
				base := int64(dirSize()) - sizes["session-a"]

				diff := map[string]int64{}
				for _, id := range []string{"session-b", "session-c"} {
					res, err := env.Fs.PrepareUpload(env.Ctx, ref, id, storage.UploadInfo{NodeExisted: true, Size: sizes[id]})
					Expect(err).ToNot(HaveOccurred())
					diff[id] = res.SizeDiff
				}

				rollback := func(id string) {
					Expect(env.Fs.RollbackUpload(env.Ctx, ref, id, storage.RollbackInfo{NodeExisted: true, SizeDiff: diff[id]})).To(Succeed())
					Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, id)).To(Succeed())
				}
				finish := func(id string, commit bool) {
					if !commit {
						rollback(id)
						return
					}
					Expect(env.Fs.CommitUpload(env.Ctx, ref, id, storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: sizes[id]})).To(Succeed())
					Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, id)).To(Succeed())
				}
				if o.cFirst {
					finish("session-c", o.commitC)
					finish("session-b", o.commitB)
				} else {
					finish("session-b", o.commitB)
					finish("session-c", o.commitC)
				}

				want := "session-a"
				committed := map[string]bool{"session-a": true, "session-b": o.commitB, "session-c": o.commitC}
				switch {
				case o.commitC:
					want = "session-c"
				case o.commitB:
					want = "session-b"
				}

				check := func() {
					Expect(blobID()).To(Equal(want))
					n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
					Expect(err).ToNot(HaveOccurred())
					Expect(n.IsProcessing(env.Ctx)).To(BeFalse())
					Expect(int64(dirSize())).To(Equal(base + sizes[want]))
					revs, err := env.Fs.ListRevisions(env.Ctx, ref)
					Expect(err).ToNot(HaveOccurred())
					for _, rev := range revs {
						revBlob, err := env.Lookup.MetadataBackend().Get(env.Ctx, n.InternalPath()+node.RevisionIDDelimiter+rev.Key[strings.LastIndex(rev.Key, node.RevisionIDDelimiter)+len(node.RevisionIDDelimiter):], prefixes.BlobIDAttr)
						Expect(err).ToNot(HaveOccurred())
						Expect(committed[string(revBlob)]).To(BeTrue(), "revision references unwritten blob %s", revBlob)
					}
				}
				check()

				// redelivered events
				Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", storage.RollbackInfo{NodeExisted: true, SizeDiff: diff["session-b"]})).To(Succeed())
				Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-c", storage.RollbackInfo{NodeExisted: true, SizeDiff: diff["session-c"]})).To(Succeed())
				check()
			},
			Entry("b commits, c commits", outcome{commitB: true, commitC: true}),
			Entry("b commits, c rolls back", outcome{commitB: true}),
			Entry("b rolls back, c commits", outcome{commitC: true}),
			Entry("b rolls back, c rolls back", outcome{}),
			Entry("c commits, b commits", outcome{commitB: true, commitC: true, cFirst: true}),
			Entry("c commits, b rolls back", outcome{commitC: true, cFirst: true}),
			Entry("c rolls back, b commits", outcome{commitB: true, cFirst: true}),
			Entry("c rolls back, b rolls back", outcome{cFirst: true}),
		)
	})

	Context("a version captured around a commit", func() {
		JustBeforeEach(func() {
			env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
		})
		body := func(size int64) storage.UploadSource {
			return storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: size}
		}
		setup := func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())
			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-a", body(10))).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-a")).To(Succeed())
			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
			Expect(err).ToNot(HaveOccurred())
		}

		// session-c overwrites the node after session-b's blob is written but before
		// the coordinator unmarks session-b
		It("is not restored as processing once its blob is written", func() {
			setup()
			Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-b", body(20))).To(Succeed())
			resC, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-c", storage.UploadInfo{NodeExisted: true, Size: 30})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-b")).To(Succeed())

			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-c", storage.RollbackInfo{NodeExisted: true, SizeDiff: resC.SizeDiff})).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-c")).To(Succeed())

			Expect(blobID()).To(Equal("session-b"))
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			Expect(n.IsProcessing(env.Ctx)).To(BeFalse())
		})

		It("cannot be restored while its upload is processing", func() {
			setup()
			_, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-c", storage.UploadInfo{NodeExisted: true, Size: 30})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-c", body(30))).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-c")).To(Succeed())

			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			revs, err := n.RevisionsWithBlobID(env.Ctx, "session-b", true)
			Expect(err).ToNot(HaveOccurred())
			Expect(revs).To(HaveLen(1))
			key := n.ID + node.RevisionIDDelimiter + strings.TrimPrefix(revs[0], n.InternalPath()+node.RevisionIDDelimiter)

			_, err = env.Fs.RestoreRevision(env.Ctx, ref, key)
			_, processing := err.(errtypes.IsResourceProcessing)
			Expect(processing).To(BeTrue(), "got %v", err)
			Expect(blobID()).To(Equal("session-c"))
		})

		Context("a revision whose upload is still processing", func() {
			var key string
			JustBeforeEach(func() {
				setup()
				_, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-c", storage.UploadInfo{NodeExisted: true, Size: 30})
				Expect(err).ToNot(HaveOccurred())
				n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
				Expect(err).ToNot(HaveOccurred())
				revs, err := n.RevisionsWithBlobID(env.Ctx, "session-b", true)
				Expect(err).ToNot(HaveOccurred())
				Expect(revs).To(HaveLen(1))
				key = n.ID + node.RevisionIDDelimiter + strings.TrimPrefix(revs[0], n.InternalPath()+node.RevisionIDDelimiter)
			})

			It("cannot be downloaded", func() {
				_, _, err := env.Fs.DownloadRevision(env.Ctx, ref, key, func(*provider.ResourceInfo) bool { return true })
				_, processing := err.(errtypes.IsResourceProcessing)
				Expect(processing).To(BeTrue(), "got %v", err)
			})

			It("cannot be deleted", func() {
				err := env.Fs.DeleteRevision(env.Ctx, ref, key)
				_, processing := err.(errtypes.IsResourceProcessing)
				Expect(processing).To(BeTrue(), "got %v", err)
				n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
				Expect(err).ToNot(HaveOccurred())
				revs, err := n.RevisionsWithBlobID(env.Ctx, "session-b", true)
				Expect(err).ToNot(HaveOccurred())
				Expect(revs).To(HaveLen(1))
			})
		})
	})

	Context("a step failing after the rollback restored the node", func() {
		var nodeDir string
		JustBeforeEach(func() {
			env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
		})
		AfterEach(func() {
			if nodeDir != "" {
				_ = os.Chmod(nodeDir, 0700)
			}
		})
		commit := func(id string, size int64) {
			Expect(env.Fs.CommitUpload(env.Ctx, ref, id, storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: size})).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, id)).To(Succeed())
		}
		prepare := func(id string, size int64, existed bool) storage.RollbackInfo {
			res, err := env.Fs.PrepareUpload(env.Ctx, ref, id, storage.UploadInfo{NodeExisted: existed, Size: size})
			Expect(err).ToNot(HaveOccurred())
			return storage.RollbackInfo{NodeExisted: existed, SizeDiff: res.SizeDiff}
		}
		// the revision files live next to the node, so a read-only directory makes
		// removing the restored revision fail after the node was restored
		failRevisionRemoval := func() {
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			nodeDir = filepath.Dir(n.InternalPath())
			Expect(os.Chmod(nodeDir, 0500)).To(Succeed())
		}
		allowRevisionRemoval := func() {
			Expect(os.Chmod(nodeDir, 0700)).To(Succeed())
		}
		revisionBlobs := func() []string {
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			var blobs []string
			for _, id := range []string{"session-a", "session-b", "session-c"} {
				revs, err := n.RevisionsWithBlobID(env.Ctx, id, false)
				Expect(err).ToNot(HaveOccurred())
				for range revs {
					blobs = append(blobs, id)
				}
			}
			return blobs
		}

		It("still reverts the folder size", func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())
			prepare("session-a", 10, false)
			commit("session-a", 10)
			base := dirSize()
			infoB := prepare("session-b", 20, true)

			failRevisionRemoval()
			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", infoB)).To(Succeed())
			allowRevisionRemoval()
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-b")).To(Succeed())
			// a redelivered rollback changes nothing
			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", infoB)).To(Succeed())

			Expect(blobID()).To(Equal("session-a"))
			Expect(dirSize()).To(Equal(base))
		})

		It("does not restore the leftover revision of an upload still processing", func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())
			prepare("session-a", 10, false)
			commit("session-a", 10)
			base := dirSize()
			infoB := prepare("session-b", 20, true)
			infoC := prepare("session-c", 30, true)

			// restores session-b's revision, but cannot remove it
			failRevisionRemoval()
			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-c", infoC)).To(Succeed())
			allowRevisionRemoval()
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-c")).To(Succeed())
			Expect(blobID()).To(Equal("session-b"))

			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", infoB)).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-b")).To(Succeed())

			Expect(blobID()).To(Equal("session-a"))
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			Expect(n.IsProcessing(env.Ctx)).To(BeFalse())
			Expect(revisionBlobs()).ToNot(ContainElement("session-b"))
			Expect(dirSize()).To(Equal(base))
		})
	})

	// PrepareUpload failed between creating the revision file and copying metadata into it
	It("skips a revision without metadata", func() {
		_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
		Expect(err).ToNot(HaveOccurred())
		res, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
		Expect(err).ToNot(HaveOccurred())
		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		// revisions from before capture numbers, so the name orders them
		revs, err := n.RevisionsWithBlobID(env.Ctx, "session-a", false)
		Expect(err).ToNot(HaveOccurred())
		Expect(revs).To(HaveLen(1))
		Expect(env.Lookup.MetadataBackend().Remove(env.Ctx, revs[0], prefixes.RevisionSeqAttr, true)).To(Succeed())
		empty := n.InternalPath() + node.RevisionIDDelimiter + time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
		Expect(os.WriteFile(empty, nil, 0600)).To(Succeed())

		Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", storage.RollbackInfo{NodeExisted: true, SizeDiff: res.SizeDiff})).To(Succeed())
		Expect(blobID()).To(Equal("session-a"))
		_, err = os.Stat(empty)
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	// A revision from before capture numbers, named after a newer mtime than the
	// version that replaced it, must not outrank the one captured after the upgrade.
	It("restores the version captured last next to an older unnumbered revision", func() {
		env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
		_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
		Expect(err).ToNot(HaveOccurred())
		upload := func(id string, existed bool, size int64, mtime time.Time) *storage.PrepareUploadResult {
			res, err := env.Fs.PrepareUpload(env.Ctx, ref, id, storage.UploadInfo{NodeExisted: existed, Size: size, MTime: mtime})
			Expect(err).ToNot(HaveOccurred())
			return res
		}
		settle := func(id string, size int64) {
			Expect(env.Fs.CommitUpload(env.Ctx, ref, id, storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: size})).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, id)).To(Succeed())
		}
		upload("session-a", false, 10, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
		settle("session-a", 10)
		upload("session-b", true, 20, time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)) // captures session-a as 2020
		settle("session-b", 20)
		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		// as if captured before the upgrade
		revs, err := n.RevisionsWithBlobID(env.Ctx, "session-a", false)
		Expect(err).ToNot(HaveOccurred())
		Expect(revs).To(HaveLen(1))
		Expect(env.Lookup.MetadataBackend().Remove(env.Ctx, revs[0], prefixes.RevisionSeqAttr, true)).To(Succeed())
		Expect(n.RemoveXattr(env.Ctx, prefixes.RevisionSeqAttr, true)).To(Succeed())

		res := upload("session-c", true, 30, time.Time{}) // captures session-b as 2010, number 1
		Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-c", storage.RollbackInfo{NodeExisted: true, SizeDiff: res.SizeDiff})).To(Succeed())
		Expect(blobID()).To(Equal("session-b"))
	})

	It("checks the commit's blob is still referenced only once it holds the node's metadata lock", func() {
		env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
		_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
		Expect(err).ToNot(HaveOccurred())

		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		revs, err := n.RevisionsWithBlobID(env.Ctx, "session-a", false)
		Expect(err).ToNot(HaveOccurred())
		Expect(revs).To(HaveLen(1))
		lock, err := lockedfile.OpenFile(env.Lookup.MetadataBackend().LockfilePath(n.InternalPath()), os.O_RDWR|os.O_CREATE, 0600)
		Expect(err).ToNot(HaveOccurred())

		done := make(chan error, 1)
		go func() {
			done <- env.Fs.CommitUpload(env.Ctx, ref, "session-a", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: 10})
		}()
		Consistently(done, "200ms").ShouldNot(Receive())
		// session-a is rolled back while its commit waits, which drops its revision
		Expect(os.RemoveAll(revs[0])).To(Succeed())
		Expect(env.Lookup.MetadataBackend().Purge(env.Ctx, revs[0])).To(Succeed())
		Expect(lock.Close()).To(Succeed())

		var commitErr error
		Eventually(done, "5s").Should(Receive(&commitErr))
		_, aborted := commitErr.(errtypes.IsAborted)
		Expect(aborted).To(BeTrue(), "got %v", commitErr)
		env.Blobstore.AssertNotCalled(GinkgoT(), "UploadFromReader", mock.Anything, mock.Anything, mock.Anything)
	})

	It("does not let a revision inherit stale metadata left at its path", func() {
		env.Cleanup()
		var err error
		env, err = helpers.NewTestEnv(messagepackConfig)
		Expect(err).ToNot(HaveOccurred())
		env.Permissions.On("AssemblePermissions", mock.Anything, mock.Anything, mock.Anything).
			Return(&provider.ResourcePermissions{InitiateFileUpload: true, Stat: true, ListFileVersions: true}, nil)
		env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
		ref.ResourceId = env.SpaceRootRes

		mtime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		_, err = env.Fs.TouchFile(env.Ctx, ref, false, "")
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10, MTime: mtime})
		Expect(err).ToNot(HaveOccurred())
		Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-a", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: 10})).To(Succeed())

		// metadata a failed purge left where session-b's revision will be created
		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		stale := n.InternalPath() + node.RevisionIDDelimiter + mtime.Format(time.RFC3339Nano)
		Expect(os.WriteFile(stale, nil, 0600)).To(Succeed())
		Expect(env.Lookup.MetadataBackend().SetMultiple(env.Ctx, stale, map[string][]byte{
			prefixes.StatusPrefix: []byte(node.ProcessingStatus + "session-gone"),
		}, true)).To(Succeed())
		Expect(os.Remove(stale)).To(Succeed())

		res, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
		Expect(err).ToNot(HaveOccurred())
		Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", storage.RollbackInfo{NodeExisted: true, SizeDiff: res.SizeDiff})).To(Succeed())
		Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-b")).To(Succeed())

		Expect(blobID()).To(Equal("session-a"))
		n, err = env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		Expect(n.IsProcessing(env.Ctx)).To(BeFalse())
	})

	It("decides ownership only once it holds the node's metadata lock", func() {
		_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
		Expect(err).ToNot(HaveOccurred())
		res, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
		Expect(err).ToNot(HaveOccurred())

		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		lock, err := lockedfile.OpenFile(env.Lookup.MetadataBackend().LockfilePath(n.InternalPath()), os.O_RDWR|os.O_CREATE, 0600)
		Expect(err).ToNot(HaveOccurred())

		done := make(chan error, 1)
		go func() {
			done <- env.Fs.RollbackUpload(env.Ctx, ref, "session-b", storage.RollbackInfo{NodeExisted: true, SizeDiff: res.SizeDiff})
		}()
		Consistently(done, "200ms").ShouldNot(Receive())
		// another upload takes the node over while the rollback waits
		Expect(env.Lookup.MetadataBackend().SetMultiple(env.Ctx, n.InternalPath(), map[string][]byte{
			prefixes.BlobIDAttr:   []byte("session-x"),
			prefixes.StatusPrefix: []byte(node.ProcessingStatus + "session-x"),
		}, false)).To(Succeed())
		Expect(lock.Close()).To(Succeed())
		Eventually(done, "5s").Should(Receive(BeNil()))
		Expect(blobID()).To(Equal("session-x"))
	})

	It("does not treat an unreadable revision as a superseded upload", func() {
		// messagepack, so the revision's metadata is a file that can be corrupted
		env.Cleanup()
		var err error
		env, err = helpers.NewTestEnv(messagepackConfig)
		Expect(err).ToNot(HaveOccurred())
		env.Permissions.On("AssemblePermissions", mock.Anything, mock.Anything, mock.Anything).
			Return(&provider.ResourcePermissions{InitiateFileUpload: true, Stat: true, ListFileVersions: true}, nil)
		ref.ResourceId = env.SpaceRootRes
		env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)

		_, err = env.Fs.TouchFile(env.Ctx, ref, false, "")
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
		Expect(err).ToNot(HaveOccurred())

		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		// session-a's own revision is gone, so only the unreadable one could reference its blob
		revs, err := n.RevisionsWithBlobID(env.Ctx, "session-a", false)
		Expect(err).ToNot(HaveOccurred())
		Expect(revs).To(HaveLen(1))
		Expect(os.RemoveAll(revs[0])).To(Succeed())
		Expect(env.Lookup.MetadataBackend().Purge(env.Ctx, revs[0])).To(Succeed())
		// a revision whose metadata cannot be decoded, written past the
		// metadata cache
		broken := n.InternalPath() + node.RevisionIDDelimiter + time.Now().UTC().Format(time.RFC3339Nano)
		Expect(os.WriteFile(broken, nil, 0600)).To(Succeed())
		Expect(os.WriteFile(broken+".mpk", []byte("not messagepack"), 0600)).To(Succeed())

		err = env.Fs.CommitUpload(env.Ctx, ref, "session-a", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: 10})
		Expect(err).To(HaveOccurred())
		_, aborted := err.(errtypes.IsAborted)
		Expect(aborted).To(BeFalse())

		// but it does not block the upload that owns the node
		Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-b", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: 20})).To(Succeed())
		n.ResetXattrsCache()
		Expect(n.IsProcessing(env.Ctx)).To(BeFalse())
	})

	It("does not purge an existing file when its previous version is gone", func() {
		_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
		Expect(err).ToNot(HaveOccurred())

		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		revs, err := n.Revisions(env.Ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(revs).To(HaveLen(1))
		Expect(n.RemoveRevision(env.Ctx, revs[0])).To(Succeed())

		err = env.Fs.RollbackUpload(env.Ctx, ref, "session-b", storage.RollbackInfo{NodeExisted: true, SizeDiff: 10})
		Expect(err).To(HaveOccurred())

		n, err = env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		Expect(n.Exists).To(BeTrue())
	})

	It("rolls back past an unreadable revision", func() {
		env.Cleanup()
		var err error
		env, err = helpers.NewTestEnv(messagepackConfig)
		Expect(err).ToNot(HaveOccurred())
		env.Permissions.On("AssemblePermissions", mock.Anything, mock.Anything, mock.Anything).
			Return(&provider.ResourcePermissions{InitiateFileUpload: true, Stat: true, ListFileVersions: true}, nil)
		ref.ResourceId = env.SpaceRootRes

		_, err = env.Fs.TouchFile(env.Ctx, ref, false, "")
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
		Expect(err).ToNot(HaveOccurred())

		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		revs, err := n.Revisions(env.Ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(revs).To(HaveLen(1))
		// a revision from before capture numbers, so the unreadable one below ranks first
		Expect(env.Lookup.MetadataBackend().Remove(env.Ctx, revs[0], prefixes.RevisionSeqAttr, true)).To(Succeed())
		broken := n.InternalPath() + node.RevisionIDDelimiter + time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)
		Expect(os.WriteFile(broken, nil, 0600)).To(Succeed())
		Expect(os.WriteFile(broken+".mpk", []byte("not messagepack"), 0600)).To(Succeed())

		Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", storage.RollbackInfo{NodeExisted: true, SizeDiff: 10})).To(Succeed())
		Expect(blobID()).To(Equal("session-a"))
	})
	It("does not restore a mark of another upload onto the node", func() {
		_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
		Expect(err).ToNot(HaveOccurred())
		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		revs, err := n.RevisionsWithBlobID(env.Ctx, "session-a", false)
		Expect(err).ToNot(HaveOccurred())
		Expect(revs).To(HaveLen(1))
		// a stuck id-less mark, as captured before only the version's own mark was kept
		Expect(env.Lookup.MetadataBackend().Set(env.Ctx, revs[0], prefixes.StatusPrefix, []byte(node.ProcessingStatus))).To(Succeed())

		Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", storage.RollbackInfo{NodeExisted: true})).To(Succeed())

		Expect(blobID()).To(Equal("session-a"))
		n.ResetXattrsCache()
		Expect(n.IsProcessing(env.Ctx)).To(BeFalse())
	})

	It("commits a superseded upload whose revision is found next to an unreadable one", func() {
		env.Cleanup()
		var err error
		env, err = helpers.NewTestEnv(messagepackConfig)
		Expect(err).ToNot(HaveOccurred())
		env.Permissions.On("AssemblePermissions", mock.Anything, mock.Anything, mock.Anything).
			Return(&provider.ResourcePermissions{InitiateFileUpload: true, Stat: true, ListFileVersions: true}, nil)
		ref.ResourceId = env.SpaceRootRes
		env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)

		_, err = env.Fs.TouchFile(env.Ctx, ref, false, "")
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-a", storage.UploadInfo{NodeExisted: false, Size: 10})
		Expect(err).ToNot(HaveOccurred())
		_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-b", storage.UploadInfo{NodeExisted: true, Size: 20})
		Expect(err).ToNot(HaveOccurred())

		n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
		Expect(err).ToNot(HaveOccurred())
		broken := n.InternalPath() + node.RevisionIDDelimiter + time.Now().UTC().Format(time.RFC3339Nano)
		Expect(os.WriteFile(broken, nil, 0600)).To(Succeed())
		Expect(os.WriteFile(broken+".mpk", []byte("not messagepack"), 0600)).To(Succeed())

		Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-a", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: 10})).To(Succeed())
	})

	// Revisions are named after the replaced version's mtime, which the client sets,
	// so the newest name is not always the version an upload replaced.
	Context("a client sends an older mtime than the version before", func() {
		older := time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)
		newer := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

		JustBeforeEach(func() {
			env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
		})
		prepare := func(id string, mtime time.Time, existed bool) storage.RollbackInfo {
			res, err := env.Fs.PrepareUpload(env.Ctx, ref, id, storage.UploadInfo{NodeExisted: existed, Size: 10, MTime: mtime})
			Expect(err).ToNot(HaveOccurred())
			return storage.RollbackInfo{NodeExisted: existed, SizeDiff: res.SizeDiff}
		}
		commit := func(id string) {
			Expect(env.Fs.CommitUpload(env.Ctx, ref, id, storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: 10})).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, id)).To(Succeed())
		}
		JustBeforeEach(func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())
			prepare("session-x", newer, false)
			commit("session-x")
		})

		It("restores the version the rolled back upload replaced", func() {
			prepare("session-a", older, true)
			commit("session-a")
			info := prepare("session-b", time.Time{}, true)

			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", info)).To(Succeed())
			Expect(blobID()).To(Equal("session-a"))
		})

		It("lets an upload still processing own the file again", func() {
			prepare("session-a", older, true)
			info := prepare("session-b", time.Time{}, true)

			Expect(env.Fs.RollbackUpload(env.Ctx, ref, "session-b", info)).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-b")).To(Succeed())
			commit("session-a")

			Expect(blobID()).To(Equal("session-a"))
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			Expect(n.IsProcessing(env.Ctx)).To(BeFalse())
		})
	})

	// An upload names the revision of the version it replaces after that version's
	// mtime, so it collides with an existing revision when a client sends the same
	// mtime again.
	Context("a revision name that is already taken", func() {
		mtime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		same := storage.UploadChecksums{SHA1: []byte("sha1"), MD5: []byte("md5"), Adler32: []byte("adler32")}
		other := storage.UploadChecksums{SHA1: []byte("sha1-2"), MD5: []byte("md5-2"), Adler32: []byte("adler32-2")}

		JustBeforeEach(func() {
			env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
			env.Blobstore.On("Delete", mock.Anything).Return(nil)
		})
		prepare := func(id string, sums storage.UploadChecksums, existed bool) storage.RollbackInfo {
			res, err := env.Fs.PrepareUpload(env.Ctx, ref, id, storage.UploadInfo{NodeExisted: existed, Size: 10, MTime: mtime, Checksums: sums})
			Expect(err).ToNot(HaveOccurred())
			return storage.RollbackInfo{NodeExisted: existed, SizeDiff: res.SizeDiff}
		}
		commit := func(id string) {
			Expect(env.Fs.CommitUpload(env.Ctx, ref, id, storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: 10})).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, id)).To(Succeed())
		}
		rollback := func(id string, info storage.RollbackInfo) {
			Expect(env.Fs.RollbackUpload(env.Ctx, ref, id, info)).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, id)).To(Succeed())
		}
		JustBeforeEach(func() {
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())
			prepare("session-x", same, false)
			commit("session-x")
		})

		It("keeps the existing revision's blob while the replaced version is processing", func() {
			infoA := prepare("session-a", same, true)
			infoB := prepare("session-b", same, true)
			env.Blobstore.AssertNotCalled(GinkgoT(), "Delete", mock.Anything)

			rollback("session-a", infoA)
			rollback("session-b", infoB)
			Expect(blobID()).To(Equal("session-x"))
		})

		It("does not delete the file's own blob for a leftover revision of it", func() {
			// a copy of the node at the name its next revision gets, as a failed
			// revision cleanup leaves it
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			leftover := n.InternalPath() + node.RevisionIDDelimiter + mtime.Format(time.RFC3339Nano)
			Expect(os.WriteFile(leftover, nil, 0600)).To(Succeed())
			Expect(env.Lookup.CopyMetadata(env.Ctx, n.InternalPath(), leftover, func(name string, value []byte) ([]byte, bool) {
				return value, strings.HasPrefix(name, prefixes.ChecksumPrefix) || name == prefixes.BlobIDAttr || name == prefixes.BlobsizeAttr || name == prefixes.MTimeAttr || name == prefixes.TypeAttr
			}, true)).To(Succeed())

			infoA := prepare("session-a", same, true)
			env.Blobstore.AssertNotCalled(GinkgoT(), "Delete", mock.MatchedBy(func(b *node.Node) bool { return b.BlobID == "session-x" }))
			rollback("session-a", infoA)
			Expect(blobID()).To(Equal("session-x"))
		})

		It("keeps both versions when a restore's new revision name is taken", func() {
			prepare("session-a", other, true)
			commit("session-a")
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			revs, err := n.RevisionsWithBlobID(env.Ctx, "session-x", false)
			Expect(err).ToNot(HaveOccurred())
			Expect(revs).To(HaveLen(1))

			// the node's mtime is the restored revision's name
			_, err = env.Fs.RestoreRevision(env.Ctx, ref, n.ID+strings.TrimPrefix(revs[0], n.InternalPath()))
			Expect(err).ToNot(HaveOccurred())

			Expect(blobID()).To(Equal("session-x"))
			revs, err = n.RevisionsWithBlobID(env.Ctx, "session-a", false)
			Expect(err).ToNot(HaveOccurred())
			Expect(revs).To(HaveLen(1))
		})

		It("does not refuse an upload when the versions differ", func() {
			prepare("session-a", other, true)
			commit("session-a")
			infoB := prepare("session-b", same, true)

			rollback("session-b", infoB)
			Expect(blobID()).To(Equal("session-a"))
		})
	})

	// Without versioning the replaced version is still kept while an upload is
	// processing, so a failed upload can be reverted, and dropped once the file
	// settles.
	Context("versioning disabled", func() {
		sizes := map[string]int64{"session-x": 10, "session-b": 20, "session-c": 30}

		JustBeforeEach(func() {
			env.Cleanup()
			var err error
			env, err = helpers.NewTestEnv(map[string]interface{}{"disable_versioning": true})
			Expect(err).ToNot(HaveOccurred())
			env.Permissions.On("AssemblePermissions", mock.Anything, mock.Anything, mock.Anything).
				Return(&provider.ResourcePermissions{InitiateFileUpload: true, Stat: true, ListFileVersions: true}, nil)
			env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
			env.Blobstore.On("Delete", mock.Anything).Return(nil)
			ref.ResourceId = env.SpaceRootRes

			_, err = env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())
			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-x", storage.UploadInfo{NodeExisted: false, Size: sizes["session-x"]})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-x", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: sizes["session-x"]})).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-x")).To(Succeed())
		})

		prepare := func(id string) storage.RollbackInfo {
			res, err := env.Fs.PrepareUpload(env.Ctx, ref, id, storage.UploadInfo{NodeExisted: true, Size: sizes[id]})
			Expect(err).ToNot(HaveOccurred())
			Expect(res.VersionCreated).To(BeFalse())
			return storage.RollbackInfo{NodeExisted: true, SizeDiff: res.SizeDiff}
		}
		// a superseded upload's commit is refused: its content can never be visible
		finish := func(id string, commit bool, info storage.RollbackInfo) bool {
			if commit {
				err := env.Fs.CommitUpload(env.Ctx, ref, id, storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: sizes[id]})
				if err == nil {
					Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, id)).To(Succeed())
					return true
				}
				_, aborted := err.(errtypes.IsAborted)
				Expect(aborted).To(BeTrue(), "got %v", err)
			}
			Expect(env.Fs.RollbackUpload(env.Ctx, ref, id, info)).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, id)).To(Succeed())
			return false
		}
		settled := func(want string, base uint64) {
			Expect(blobID()).To(Equal(want))
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			Expect(n.IsProcessing(env.Ctx)).To(BeFalse())
			Expect(dirSize()).To(Equal(base + uint64(sizes[want])))
			revs, err := filepath.Glob(n.InternalPath() + node.RevisionIDDelimiter + "*")
			Expect(err).ToNot(HaveOccurred())
			Expect(revs).To(BeEmpty())
			env.Blobstore.AssertNotCalled(GinkgoT(), "Delete", mock.MatchedBy(func(b *node.Node) bool { return b.BlobID == want }))
		}

		It("keeps the file when the upload fails", func() {
			base := dirSize() - uint64(sizes["session-x"])
			info := prepare("session-b")
			listed, err := env.Fs.ListRevisions(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			Expect(listed).To(BeEmpty())
			finish("session-b", false, info)
			settled("session-x", base)
		})

		It("drops the replaced version and its blob once the upload commits", func() {
			base := dirSize() - uint64(sizes["session-x"])
			info := prepare("session-b")
			Expect(finish("session-b", true, info)).To(BeTrue())
			settled("session-b", base)
			env.Blobstore.AssertCalled(GinkgoT(), "Delete", mock.MatchedBy(func(b *node.Node) bool { return b.BlobID == "session-x" }))
		})

		It("does not leak the blob of an upload superseded during its blob write", func() {
			prepare("session-b")
			prepare("session-c")
			env.Blobstore.ExpectedCalls = nil
			env.Blobstore.On("Delete", mock.Anything).Return(nil)
			env.Blobstore.On("UploadFromReader", mock.MatchedBy(func(b *node.Node) bool { return b.BlobID == "session-b" }), mock.Anything, mock.Anything).
				Run(func(mock.Arguments) {
					// session-c commits while session-b's blob is being written
					Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-c", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: sizes["session-c"]})).To(Succeed())
				}).Return(nil)
			env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)

			err := env.Fs.CommitUpload(env.Ctx, ref, "session-b", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: sizes["session-b"]})
			if err == nil {
				n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
				Expect(err).ToNot(HaveOccurred())
				revs, err := n.RevisionsWithBlobID(env.Ctx, "session-b", false)
				Expect(err).ToNot(HaveOccurred())
				Expect(revs).ToNot(BeEmpty(), "session-b's blob is written but nothing references it")
				return
			}
			env.Blobstore.AssertCalled(GinkgoT(), "Delete", mock.MatchedBy(func(b *node.Node) bool { return b.BlobID == "session-b" }))
		})

		It("keeps the versions created while versioning was enabled", func() {
			prepare("session-b")
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			revs, err := n.RevisionsWithBlobID(env.Ctx, "session-x", false)
			Expect(err).ToNot(HaveOccurred())
			Expect(revs).To(HaveLen(1))
			// as if it was created before versioning was disabled
			if err := env.Lookup.MetadataBackend().Remove(env.Ctx, revs[0], prefixes.TransientRevisionAttr, true); err != nil {
				Expect(metadata.IsAttrUnset(err)).To(BeTrue(), "got %v", err)
			}

			Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-b", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: sizes["session-b"]})).To(Succeed())
			_, err = os.Stat(revs[0])
			Expect(err).ToNot(HaveOccurred())
			env.Blobstore.AssertNotCalled(GinkgoT(), "Delete", mock.Anything)
			listed, err := env.Fs.ListRevisions(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			Expect(listed).To(HaveLen(1))
		})

		It("keeps the blob of a dropped revision while a kept one references it", func() {
			prepare("session-b")
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			revs, err := n.RevisionsWithBlobID(env.Ctx, "session-x", false)
			Expect(err).ToNot(HaveOccurred())
			Expect(revs).To(HaveLen(1))
			attrs, err := env.Lookup.MetadataBackend().All(env.Ctx, revs[0])
			Expect(err).ToNot(HaveOccurred())
			delete(attrs, prefixes.TransientRevisionAttr)
			// a kept revision of the same blob, e.g. one a revert failed to remove
			kept := n.InternalPath() + node.RevisionIDDelimiter + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
			Expect(os.WriteFile(kept, nil, 0600)).To(Succeed())
			Expect(env.Lookup.MetadataBackend().SetMultiple(env.Ctx, kept, attrs, false)).To(Succeed())

			Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-b", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: sizes["session-b"]})).To(Succeed())

			_, err = os.Stat(kept)
			Expect(err).ToNot(HaveOccurred())
			env.Blobstore.AssertNotCalled(GinkgoT(), "Delete", mock.MatchedBy(func(b *node.Node) bool { return b.BlobID == "session-x" }))
		})

		DescribeTable("overlapping uploads end on the last committed version",
			func(commitB, commitC, cFirst bool) {
				base := dirSize() - uint64(sizes["session-x"])
				infoB := prepare("session-b")
				infoC := prepare("session-c")
				var okB, okC bool
				if cFirst {
					okC = finish("session-c", commitC, infoC)
					okB = finish("session-b", commitB, infoB)
				} else {
					okB = finish("session-b", commitB, infoB)
					okC = finish("session-c", commitC, infoC)
				}
				want := "session-x"
				switch {
				case okC:
					want = "session-c"
				case okB:
					want = "session-b"
				}
				settled(want, base)
			},
			Entry("b commits, c commits", true, true, false),
			Entry("b commits, c rolls back", true, false, false),
			Entry("b rolls back, c commits", false, true, false),
			Entry("b rolls back, c rolls back", false, false, false),
			Entry("c commits, b commits", true, true, true),
			Entry("c commits, b rolls back", true, false, true),
			Entry("c rolls back, b commits", false, true, true),
			Entry("c rolls back, b rolls back", false, false, true),
		)
	})

	// "ocis storage-users uploads delete-stale-nodes" sends RevertRevision for every
	// metadata file marked processing whose upload session is gone, revisions included.
	Context("a stale upload reverted by RevertRevision", func() {
		JustBeforeEach(func() {
			env.Blobstore.On("UploadFromReader", mock.Anything, mock.Anything, mock.Anything).Return(nil)
			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())
			_, err = env.Fs.PrepareUpload(env.Ctx, ref, "session-x", storage.UploadInfo{NodeExisted: false, Size: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.CommitUpload(env.Ctx, ref, "session-x", storage.UploadSource{Body: io.NopCloser(strings.NewReader("")), Length: 10})).To(Succeed())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, false, "session-x")).To(Succeed())
		})
		prepare := func(id string, size int64) {
			_, err := env.Fs.PrepareUpload(env.Ctx, ref, id, storage.UploadInfo{NodeExisted: true, Size: size})
			Expect(err).ToNot(HaveOccurred())
		}
		revert := func(opaqueID string) {
			ch := make(chan events.Event, 1)
			ch <- events.Event{Event: events.RevertRevision{ResourceID: &provider.ResourceId{SpaceId: env.SpaceRootRes.SpaceId, OpaqueId: opaqueID}}}
			close(ch)
			env.Fs.ConsumeRevisionEvents(ch)
		}
		node_ := func() *node.Node {
			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			return n
		}

		It("reverts the node and its folder size", func() {
			base := dirSize() - 10
			prepare("session-b", 20)
			revert(node_().ID)

			Expect(blobID()).To(Equal("session-x"))
			Expect(node_().IsProcessing(env.Ctx)).To(BeFalse())
			Expect(dirSize()).To(Equal(base + 10))
		})

		It("leaves an upload still processing owning the node", func() {
			prepare("session-a", 10)
			prepare("session-b", 20)
			revert(node_().ID)

			Expect(blobID()).To(Equal("session-a"))
			id, err := node_().ProcessingID(env.Ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(id).To(Equal("session-a"))
		})

		It("leaves an upload whose session still exists alone", func() {
			prepare("session-b", 20)
			// a new upload took over after the command found the node stale
			Expect(os.MkdirAll(env.Options.UploadDirectory, 0700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(env.Options.UploadDirectory, "session-b.info"), []byte("{}"), 0600)).To(Succeed())
			revert(node_().ID)

			Expect(blobID()).To(Equal("session-b"))
			Expect(node_().IsProcessing(env.Ctx)).To(BeTrue())
		})

		It("leaves the upload alone when its session cannot be checked", func() {
			prepare("session-b", 20)
			// a file in place of the upload directory fails the stat with ENOTDIR, standing
			// in for an I/O error, timeout or permission error
			Expect(os.RemoveAll(env.Options.UploadDirectory)).To(Succeed())
			Expect(os.WriteFile(env.Options.UploadDirectory, nil, 0600)).To(Succeed())
			revert(node_().ID)

			Expect(blobID()).To(Equal("session-b"))
			Expect(node_().IsProcessing(env.Ctx)).To(BeTrue())
		})

		It("drops a stale revision instead of treating it as a node", func() {
			prepare("session-a", 10)
			prepare("session-b", 20)
			n := node_()
			revs, err := n.RevisionsWithBlobID(env.Ctx, "session-a", true)
			Expect(err).ToNot(HaveOccurred())
			Expect(revs).To(HaveLen(1))

			// session-a's upload session is gone
			revert(n.ID + strings.TrimPrefix(revs[0], n.InternalPath()))

			_, err = os.Stat(revs[0])
			Expect(os.IsNotExist(err)).To(BeTrue())
			Expect(blobID()).To(Equal("session-b"))
		})
	})

	Context("new node (NodeExists=false)", func() {
		It("returns nil without error", func() {
			missingRef := &provider.Reference{
				ResourceId: env.SpaceRootRes,
				Path:       "/dir1/does-not-exist.txt",
			}
			Expect(env.Fs.RollbackUpload(env.Ctx, missingRef, "any-session-id", storage.RollbackInfo{})).To(Succeed())
		})
	})

	// A node whose metadata is gone but whose file remains, e.g. because an
	// ancestor was trashed while the upload was in flight. ReadNode fails on the
	// missing parent id, so the rollback has only the session to go on.
	Context("orphaned node: the metadata is unreadable", func() {
		var (
			idRef    *provider.Reference
			nodePath string
			dir1Ref  *provider.Reference
			info     storage.RollbackInfo
		)

		// parentSize is the size dir1 accounts for, which the propagation moves.
		parentSize := func() uint64 {
			parentInfo, err := env.Fs.GetMD(env.Ctx, dir1Ref, []string{}, []string{})
			Expect(err).ToNot(HaveOccurred())
			return parentInfo.Size
		}

		// orphan prepares an upload, then purges the target's metadata. It returns
		// the parent size from before the optimistic propagation.
		orphan := func() uint64 {
			dir1Ref = &provider.Reference{ResourceId: env.SpaceRootRes, Path: "/dir1"}
			sizeBefore := parentSize()

			_, err := env.Fs.TouchFile(env.Ctx, ref, false, "")
			Expect(err).ToNot(HaveOccurred())

			n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
			Expect(err).ToNot(HaveOccurred())
			nodePath = n.InternalPath()
			// Address the node by id: the path walk needs the parent metadata the
			// purge below destroys.
			idRef = &provider.Reference{ResourceId: &provider.ResourceId{
				StorageId: env.SpaceRootRes.GetStorageId(),
				SpaceId:   env.SpaceRootRes.GetSpaceId(),
				OpaqueId:  n.ID,
			}}

			result, err := env.Fs.PrepareUpload(env.Ctx, ref, "session-orphan", storage.UploadInfo{
				NodeExisted: false,
				Size:        30,
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(env.Fs.MarkProcessing(env.Ctx, ref, true, "session-orphan")).To(Succeed())
			Expect(parentSize()).To(Equal(sizeBefore+30), "the optimistic size should be propagated")

			// Purge, not remove: the cached attributes have to go too.
			Expect(env.Lookup.MetadataBackend().Purge(env.Ctx, nodePath)).To(Succeed())
			_, err = env.Lookup.NodeFromResource(env.Ctx, idRef)
			Expect(err).To(HaveOccurred(), "the node should be unreadable")

			info = storage.RollbackInfo{
				SizeDiff: result.SizeDiff,
				NodeID:   idRef.GetResourceId().GetOpaqueId(),
				ParentID: n.ParentID,
				Filename: "rollback-target.txt",
				Size:     30,
			}
			return sizeBefore
		}

		It("releases the quota and removes the unreachable node", func() {
			sizeBefore := orphan()

			Expect(env.Fs.RollbackUpload(env.Ctx, idRef, "session-orphan", info)).To(Succeed())

			Expect(parentSize()).To(Equal(sizeBefore))

			_, err := os.Stat(nodePath)
			Expect(err).To(HaveOccurred(), "the orphaned node should be gone")
		})

		// Without them there is no way to reach the parent, so report the failure
		// rather than pretending the upload was rolled back.
		It("reports the lookup failure when the session carries no ids", func() {
			orphan()

			err := env.Fs.RollbackUpload(env.Ctx, idRef, "session-orphan", storage.RollbackInfo{SizeDiff: 30})

			Expect(err).To(MatchError(ContainSubstring("node lookup failed")))
			_, statErr := os.Stat(nodePath)
			Expect(statErr).ToNot(HaveOccurred(), "the node should be left for a retry")
		})

		// The space is what the propagation walks up to, so there is nothing to
		// walk without it.
		It("reports the lookup failure when the reference names no space", func() {
			orphan()

			err := env.Fs.RollbackUpload(env.Ctx, &provider.Reference{Path: "/dir1/rollback-target.txt"}, "session-orphan", info)

			Expect(err).To(MatchError(ContainSubstring("node lookup failed")))
			_, statErr := os.Stat(nodePath)
			Expect(statErr).ToNot(HaveOccurred(), "the node should be left for a retry")
		})

		// Removing the node first would destroy the parent id the retry needs.
		It("keeps the node when the quota cannot be released", func() {
			orphan()
			// A parent id pointing nowhere fails the walk up the tree.
			info.ParentID = "does-not-exist"

			err := env.Fs.RollbackUpload(env.Ctx, idRef, "session-orphan", info)

			Expect(err).To(MatchError(ContainSubstring("could not revert propagate")))
			_, statErr := os.Stat(nodePath)
			Expect(statErr).ToNot(HaveOccurred(), "the node should be left for a retry")
		})
	})
})
