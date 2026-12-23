package decomposedfs_test

import (
	"bytes"
	"fmt"
	"io"
	"math/rand"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/google/uuid"
	"github.com/owncloud/reva/v2/pkg/errtypes"
	"github.com/owncloud/reva/v2/pkg/storage"
	"github.com/owncloud/reva/v2/pkg/storage/cache"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/aspects"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/lookup"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/metadata/prefixes"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/node"
	helpers "github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/testhelpers"
	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/tree"
	"github.com/owncloud/reva/v2/pkg/store"
	"github.com/owncloud/reva/v2/pkg/utils"
	"github.com/pkg/xattr"
	"github.com/rs/zerolog"
	"github.com/shamaton/msgpack/v2"
)

var markRaceBackends = []string{"messagepack", "xattrs"}

// blobIndex remembers which blobs exist and their sizes, but not their content, so a
// long-running concurrency test does not grow with every read. Like the s3ng
// blobstore, Download fails for a missing blob or one of another size.
type blobIndex struct {
	mu    sync.Mutex
	blobs map[string]int64
	// failDownloads makes Download fail as a blobstore that is not reachable does
	failDownloads atomic.Bool
	// onUpload runs while an upload finalizes, between setting and clearing its mark
	onUpload atomic.Pointer[func()]
}

func blobKey(n *node.Node) string { return n.SpaceID + "/" + n.BlobID }

func (b *blobIndex) Upload(n *node.Node, source string) error {
	if f := b.onUpload.Load(); f != nil {
		(*f)()
	}
	fi, err := os.Stat(source)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.blobs[blobKey(n)] = fi.Size()
	return nil
}

func (b *blobIndex) Download(n *node.Node) (io.ReadCloser, error) {
	if b.failDownloads.Load() {
		return nil, fmt.Errorf("blobstore unavailable")
	}
	b.mu.Lock()
	size, ok := b.blobs[blobKey(n)]
	b.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("blob %s not found", blobKey(n))
	}
	if size != n.Blobsize {
		return nil, fmt.Errorf("blob %s has %d bytes, expected %d", blobKey(n), size, n.Blobsize)
	}
	return io.NopCloser(bytes.NewReader(nil)), nil
}

func (b *blobIndex) Delete(n *node.Node) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.blobs, blobKey(n))
	return nil
}

func withBlobstore(bs tree.Blobstore) func(*aspects.Aspects) {
	return func(a *aspects.Aspects) {
		lu := a.Lookup.(*lookup.Lookup)
		a.Tree = tree.New(lu, bs, lu.Options, store.Create(), &zerolog.Logger{})
	}
}

type markRaceEnv struct {
	env     *helpers.TestEnv
	backend string
	ref     *provider.Reference
	path    string
	key     string
	shared  cache.FileMetadataCache
	blobs   *blobIndex

	readStats string
}

// newMarkRaceEnv creates a file with one finished upload on a storage that, like the
// system storage, has versioning disabled and a shared file metadata cache.
func newMarkRaceEnv(t *testing.T, backend string) *markRaceEnv {
	t.Helper()
	blobs := &blobIndex{blobs: map[string]int64{}}
	env, err := helpers.NewTestEnv(map[string]interface{}{
		"metadata_backend":   backend,
		"disable_versioning": true,
		"filemetadatacache":  map[string]interface{}{"cache_store": "memory", "cache_database": uuid.NewString()},
	}, withRealPermissions, withBlobstore(blobs))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(env.Cleanup)

	ref := &provider.Reference{ResourceId: env.SpaceRootRes, Path: "./received.json"}
	e := &markRaceEnv{env: env, backend: backend, ref: ref, blobs: blobs,
		shared: cache.GetFileMetadataCache(env.Options.FileMetadataCache)}
	if err := e.upload([]byte(uuid.NewString())); err != nil {
		t.Fatal(err)
	}
	n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
	if err != nil || !n.Exists {
		t.Fatalf("node not created: %v", err)
	}
	e.path = n.InternalPath()
	// the cache key of a node: messagepack keys by the path below the root, xattrs
	// by the full path
	e.key = strings.TrimPrefix(n.InternalPath(), env.Options.Root+"/")
	if backend == "xattrs" {
		e.key = strings.TrimPrefix(n.InternalPath(), "/")
	}
	return e
}

// upload runs one complete upload.
func (e *markRaceEnv) upload(content []byte) error {
	ids, err := e.env.Fs.InitiateUpload(e.env.Ctx, e.ref, int64(len(content)), map[string]string{})
	if err != nil {
		return err
	}
	_, err = e.env.Fs.Upload(e.env.Ctx, storage.UploadRequest{
		Ref:    &provider.Reference{Path: "/" + ids["simple"]},
		Body:   io.NopCloser(bytes.NewReader(content)),
		Length: int64(len(content)),
	}, nil)
	return err
}

// diskAttr reads an attribute of the node from where it is stored, bypassing every cache.
func (e *markRaceEnv) diskAttr(t *testing.T, key string) string {
	t.Helper()
	if e.backend == "xattrs" {
		v, err := xattr.Get(e.path, key)
		if err != nil && !xattrUnset(err) {
			t.Fatal(err)
		}
		return string(v)
	}
	raw, err := os.ReadFile(e.env.Lookup.MetadataBackend().MetadataPath(e.path))
	if err != nil {
		t.Fatal(err)
	}
	attrs := map[string][]byte{}
	if err := msgpack.Unmarshal(raw, &attrs); err != nil {
		t.Fatal(err)
	}
	return string(attrs[key])
}

func xattrUnset(err error) bool {
	xerr, ok := err.(*xattr.Error)
	return ok && xerr.Err == xattr.ENOATTR
}

func (e *markRaceEnv) diskStatus(t *testing.T) string {
	return e.diskAttr(t, prefixes.StatusPrefix)
}

// setStoredMark writes a processing mark for blobID onto the stored attributes, as a
// leaked mark or an upload in progress leaves it.
func (e *markRaceEnv) setStoredMark(t *testing.T, blobID string) {
	t.Helper()
	if err := e.env.Lookup.MetadataBackend().SetMultiple(e.env.Ctx, e.path, map[string][]byte{
		prefixes.StatusPrefix: []byte(node.ProcessingStatus + blobID),
		prefixes.BlobIDAttr:   []byte(blobID),
	}, true); err != nil {
		t.Fatal(err)
	}
}

func (e *markRaceEnv) download() error {
	_, rc, err := e.env.Fs.Download(e.env.Ctx, e.ref, func(*provider.ResourceInfo) bool { return true })
	if rc != nil {
		_ = rc.Close()
	}
	return err
}

func (e *markRaceEnv) stat(t *testing.T) *provider.ResourceInfo {
	t.Helper()
	ri, err := e.env.Fs.GetMD(e.env.Ctx, e.ref, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ri
}

func statProcessing(ri *provider.ResourceInfo) bool {
	return utils.ReadPlainFromOpaque(ri.GetOpaque(), "status") == "processing"
}

// pushStale puts attrs into the shared cache, as a reader does that read the node
// before its last write and pushed what it read after it.
func (e *markRaceEnv) pushStale(t *testing.T, attrs map[string][]byte) {
	t.Helper()
	if err := e.shared.PushToCache(e.key, attrs); err != nil {
		t.Fatal(err)
	}
}

func (e *markRaceEnv) attrs(t *testing.T) map[string][]byte {
	t.Helper()
	attrs, err := e.env.Lookup.MetadataBackend().All(e.env.Ctx, e.path)
	if err != nil {
		t.Fatal(err)
	}
	return attrs
}

// staleProcessingView is the node as the cache shows it to a reader that read it while
// the upload that wrote it was finalizing.
func (e *markRaceEnv) staleProcessingView(t *testing.T) map[string][]byte {
	t.Helper()
	stale := e.attrs(t)
	stale[prefixes.StatusPrefix] = []byte(node.ProcessingStatus + string(stale[prefixes.BlobIDAttr]))
	return stale
}

func isTooEarly(err error) bool {
	_, ok := err.(errtypes.IsTooEarly)
	return ok
}

// TestUploadAfterStaleCacheWriteDuringFinalize replays the race deterministically: a
// reader missed the shared cache, read the node before the upload set its mark, and
// pushed that older state while the upload finalized. The upload must still clear
// its own mark.
func TestUploadAfterStaleCacheWriteDuringFinalize(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			before := e.attrs(t)
			push := func() { _ = e.shared.PushToCache(e.key, before) }
			e.blobs.onUpload.Store(&push)
			err := e.upload([]byte(uuid.NewString()))
			e.blobs.onUpload.Store(nil)
			if err != nil {
				t.Fatalf("upload failed: %v", err)
			}

			if disk := e.diskStatus(t); disk != "" {
				t.Errorf("finished upload left the processing mark on disk: %q", disk)
			}
			if err := e.download(); err != nil {
				t.Errorf("node not readable after the upload finished: %v", err)
			}
		})
	}
}

// TestDownloadClearsLeakedProcessingMark: a finished upload whose mark was left behind,
// on disk and in the cache, must not block reads, as its blob is written.
func TestDownloadClearsLeakedProcessingMark(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			e.setStoredMark(t, e.diskAttr(t, prefixes.BlobIDAttr))

			if err := e.download(); err != nil {
				t.Fatalf("download of a finished upload with a leaked mark failed: %v", err)
			}
			if disk := e.diskStatus(t); disk != "" {
				t.Errorf("leaked mark still on disk: %q", disk)
			}
			if err := e.upload([]byte(uuid.NewString())); err != nil {
				t.Errorf("next upload failed: %v", err)
			}
		})
	}
}

// TestDownloadAfterStaleProcessingCacheEntry: a reader put the state from before the
// upload cleared the mark into the cache. Disk is clean, reads must be too.
func TestDownloadAfterStaleProcessingCacheEntry(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			e.pushStale(t, e.staleProcessingView(t))

			if err := e.download(); err != nil {
				t.Fatalf("download failed on a stale cache entry: %v", err)
			}
			if err := e.download(); err != nil {
				t.Errorf("cache still stale after the first read: %v", err)
			}
		})
	}
}

// TestDownloadAfterStaleCacheEntryOfReplacedBlob: the stale processing view names a
// blob a later upload has replaced and that is gone. The download must read the blob
// that is stored now.
func TestDownloadAfterStaleCacheEntryOfReplacedBlob(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			stale := e.staleProcessingView(t)
			oldBlob := string(stale[prefixes.BlobIDAttr])
			if err := e.upload([]byte(uuid.NewString())); err != nil {
				t.Fatal(err)
			}
			if err := e.blobs.Delete(&node.Node{SpaceID: e.env.SpaceRootRes.SpaceId, BlobID: oldBlob}); err != nil {
				t.Fatal(err)
			}
			e.pushStale(t, stale)

			if err := e.download(); err != nil {
				t.Errorf("download read the replaced blob from the stale cache entry: %v", err)
			}
		})
	}
}

// TestStatAfterStaleProcessingCacheEntry: a stale processing view in the cache while
// the disk is clean must not make a stat report processing, which makes ocdav refuse
// the GET with 425, and the stale entry must be dropped.
func TestStatAfterStaleProcessingCacheEntry(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			e.pushStale(t, e.staleProcessingView(t))

			if statProcessing(e.stat(t)) {
				t.Errorf("stat reports processing for a node whose mark is gone from disk")
			}
			if v, _ := e.env.Lookup.MetadataBackend().Get(e.env.Ctx, e.path, prefixes.StatusPrefix); len(v) > 0 {
				t.Errorf("the cache still serves the stale processing mark %q", v)
			}
		})
	}
}

// TestStatAfterStaleCacheEntryReportsStoredSize: the stale processing view in the
// cache is of an earlier, smaller upload. A stat must report the size that is stored,
// matching the etag and checksum it reports.
func TestStatAfterStaleCacheEntryReportsStoredSize(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			stale := e.staleProcessingView(t)
			if err := e.upload(bytes.Repeat([]byte("x"), 100)); err != nil {
				t.Fatal(err)
			}
			e.pushStale(t, stale)

			if size := e.stat(t).GetSize(); size != 100 {
				t.Errorf("stat size = %d, want the stored size 100", size)
			}
		})
	}
}

// TestStatOfUploadInProgress: while an upload is in progress, a stat reports it.
func TestStatOfUploadInProgress(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			e.setStoredMark(t, uuid.NewString())
			if !statProcessing(e.stat(t)) {
				t.Errorf("stat does not report the upload in progress")
			}
		})
	}
}

// TestDownloadOfUploadInProgressStaysRefused: while an upload's blob is not written,
// the mark is real and reads must keep being refused, also if its upload ended
// without writing the blob: a read cannot tell.
func TestDownloadOfUploadInProgressStaysRefused(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			sessionID := uuid.NewString()
			e.setStoredMark(t, sessionID)

			if err := e.download(); !isTooEarly(err) {
				t.Errorf("expected TooEarly while the upload is in progress, got %v", err)
			}
			if disk := e.diskStatus(t); disk != node.ProcessingStatus+sessionID {
				t.Errorf("mark of the upload in progress changed: %q", disk)
			}
			if blobID := e.diskAttr(t, prefixes.BlobIDAttr); blobID != sessionID {
				t.Errorf("node changed by a download: blob id %q, want %q", blobID, sessionID)
			}
		})
	}
}

// TestDownloadKeepsTouchFileProcessingMark: TouchFile can mark a new file as
// processing without an upload. A download must not touch that file.
func TestDownloadKeepsTouchFileProcessingMark(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			ref := &provider.Reference{ResourceId: e.env.SpaceRootRes, Path: "./export.zip"}
			if err := e.env.Fs.TouchFile(e.env.Ctx, ref, true, ""); err != nil {
				t.Fatal(err)
			}

			_, rc, err := e.env.Fs.Download(e.env.Ctx, ref, func(*provider.ResourceInfo) bool { return true })
			if rc != nil {
				_ = rc.Close()
			}
			if !isTooEarly(err) {
				t.Errorf("expected TooEarly for a file marked by TouchFile, got %v", err)
			}
			n, err := e.env.Lookup.NodeFromResource(e.env.Ctx, ref)
			if err != nil || !n.Exists {
				t.Fatalf("file marked by TouchFile is gone after a download: %v", err)
			}
		})
	}
}

// TestDownloadKeepsLeakedMarkWhileBlobstoreFails: if the blob of a leaked mark cannot
// be read right now, nothing proves it is written. The download stays refused and the
// node unchanged.
func TestDownloadKeepsLeakedMarkWhileBlobstoreFails(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			blobID := e.diskAttr(t, prefixes.BlobIDAttr)
			e.setStoredMark(t, blobID)
			e.blobs.failDownloads.Store(true)

			if err := e.download(); !isTooEarly(err) {
				t.Errorf("expected TooEarly while the blobstore fails, got %v", err)
			}
			if got := e.diskAttr(t, prefixes.BlobIDAttr); got != blobID {
				t.Errorf("node changed while the blobstore fails: blob id %q, want %q", got, blobID)
			}

			e.blobs.failDownloads.Store(false)
			if err := e.download(); err != nil {
				t.Errorf("download once the blobstore is back failed: %v", err)
			}
		})
	}
}

// TestDownloadWithMissingMetadataFileStaysRefused: while the metadata file of a node
// is missing, e.g. during a purge or a move, nothing is stored to confirm or refute
// the processing mark in the cache. The download must not succeed with an empty body.
func TestDownloadWithMissingMetadataFileStaysRefused(t *testing.T) {
	e := newMarkRaceEnv(t, "messagepack")
	e.pushStale(t, e.staleProcessingView(t))
	if err := os.Remove(e.env.Lookup.MetadataBackend().MetadataPath(e.path)); err != nil {
		t.Fatal(err)
	}

	if err := e.download(); err == nil {
		t.Errorf("download succeeded although the metadata file is missing")
	}
}

// startReaders downloads the node concurrently until stopped. A fraction of the
// reads first drops the shared cache entry, as an expired TTL or a failed store
// read does.
func (e *markRaceEnv) startReaders(readers int, missRatio float64) (stop func()) {
	var done atomic.Bool
	var wg sync.WaitGroup
	var reads, failed atomic.Int64
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func(seed int64, r int) {
			defer wg.Done()
			rnd := rand.New(rand.NewSource(seed))
			for !done.Load() {
				if rnd.Float64() < missRatio {
					_ = e.shared.RemoveMetadata(e.key)
				}
				reads.Add(1)
				if err := e.download(); err != nil {
					failed.Add(1)
				}
				if r%2 == 0 {
					time.Sleep(200 * time.Microsecond)
				}
			}
		}(int64(r)+1, r)
	}
	return func() {
		done.Store(true)
		wg.Wait()
		e.readStats = fmt.Sprintf("reads=%d failed=%d", reads.Load(), failed.Load())
	}
}

// TestProcessingMarkSurvivesConcurrentCacheMiss: readers that miss the shared metadata
// cache must not make finished uploads keep their processing mark. It takes minutes,
// so it only runs with RUN_STRESS_TESTS set.
func TestProcessingMarkSurvivesConcurrentCacheMiss(t *testing.T) {
	if os.Getenv("RUN_STRESS_TESTS") == "" {
		t.Skip("concurrency stress test, set RUN_STRESS_TESTS to run it")
	}
	e := newMarkRaceEnv(t, "messagepack")
	stop := e.startReaders(4, 0.2)

	const uploads = 3000
	leaked := 0
	for i := 0; i < uploads; i++ {
		if err := e.upload([]byte(uuid.NewString())); err != nil {
			stop()
			t.Fatalf("upload %d failed: %v", i, err)
		}
		if s := e.diskStatus(t); s != "" {
			leaked++
		}
	}
	stop()
	t.Logf("readers: %s", e.readStats)
	if leaked > 0 {
		t.Errorf("%d of %d finished uploads left the processing mark on disk", leaked, uploads)
	}
}
