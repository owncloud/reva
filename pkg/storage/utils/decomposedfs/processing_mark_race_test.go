package decomposedfs_test

import (
	"bytes"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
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
}

func blobKey(n *node.Node) string { return n.SpaceID + "/" + n.BlobID }

func (b *blobIndex) Upload(n *node.Node, source string) error {
	fi, err := os.Stat(source)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.blobs[blobKey(n)] = fi.Size()
	return nil
}

func (b *blobIndex) UploadFromReader(n *node.Node, r io.Reader, _ int64) error {
	size, err := io.Copy(io.Discard, r)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.blobs[blobKey(n)] = size
	return nil
}

func (b *blobIndex) Download(n *node.Node) (io.ReadCloser, error) {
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

func withBlobIndex(a *aspects.Aspects) {
	lu := a.Lookup.(*lookup.Lookup)
	a.Tree = tree.New(lu, &blobIndex{blobs: map[string]int64{}}, lu.Options, store.Create(), &zerolog.Logger{})
}

type markRaceEnv struct {
	env     *helpers.TestEnv
	backend string
	ref     *provider.Reference
	path    string
	key     string
	shared  cache.FileMetadataCache

	readStats string
}

// newMarkRaceEnv creates a file with one finished upload on a storage that, like the
// system storage, has versioning disabled and a shared file metadata cache.
func newMarkRaceEnv(t *testing.T, backend string) *markRaceEnv {
	t.Helper()
	env, err := helpers.NewTestEnv(map[string]interface{}{
		"metadata_backend":   backend,
		"disable_versioning": true,
		"filemetadatacache":  map[string]interface{}{"cache_store": "memory", "cache_database": uuid.NewString()},
	}, withRealPermissions, withBlobIndex)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(env.Cleanup)
	// the upload coordinator keeps its sessions here
	if err := os.MkdirAll(env.Options.UploadDirectory, 0700); err != nil {
		t.Fatal(err)
	}

	ref := &provider.Reference{ResourceId: env.SpaceRootRes, Path: "./received.json"}
	if _, err := env.Fs.TouchFile(env.Ctx, ref, false, ""); err != nil {
		t.Fatal(err)
	}
	n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
	if err != nil || !n.Exists {
		t.Fatalf("node not created: %v", err)
	}
	// the cache key of a node: messagepack keys by the path below the root, xattrs
	// by the full path
	key := strings.TrimPrefix(n.InternalPath(), env.Options.Root+"/")
	if backend == "xattrs" {
		key = strings.TrimPrefix(n.InternalPath(), "/")
	}
	e := &markRaceEnv{
		env:     env,
		backend: backend,
		ref:     ref,
		path:    n.InternalPath(),
		key:     key,
		shared:  cache.GetFileMetadataCache(env.Options.FileMetadataCache),
	}
	if err := e.upload(false); err != nil {
		t.Fatal(err)
	}
	return e
}

// upload runs one complete upload the way the upload coordinator does, which keeps
// the session's info file until the upload is committed.
func (e *markRaceEnv) upload(nodeExisted bool) error {
	sessionID := uuid.NewString()
	info := filepath.Join(e.env.Options.UploadDirectory, sessionID+".info")
	if err := os.WriteFile(info, []byte("{}"), 0600); err != nil {
		return err
	}
	defer os.Remove(info)
	if err := e.prepare(sessionID, nodeExisted); err != nil {
		return err
	}
	content := []byte(sessionID)
	return e.env.Fs.CommitUpload(e.env.Ctx, e.ref, sessionID, storage.UploadSource{
		Body:   io.NopCloser(bytes.NewReader(content)),
		Length: int64(len(content)),
	})
}

func (e *markRaceEnv) prepare(sessionID string, nodeExisted bool) error {
	_, err := e.env.Fs.PrepareUpload(e.env.Ctx, e.ref, sessionID, storage.UploadInfo{
		NodeExisted: nodeExisted,
		Size:        int64(len(sessionID)),
	})
	return err
}

// keepSession creates the info file the upload coordinator keeps while an upload runs.
func (e *markRaceEnv) keepSession(t *testing.T, sessionID string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.env.Options.UploadDirectory, sessionID+".info"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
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

func (e *markRaceEnv) download() error {
	_, rc, err := e.env.Fs.Download(e.env.Ctx, e.ref, func(*provider.ResourceInfo) bool { return true })
	if rc != nil {
		_ = rc.Close()
	}
	return err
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

// startReaders downloads the node concurrently until stopped. A fraction of the
// reads first drops the shared cache entry, as an expired TTL or a failed store
// read does.
func (e *markRaceEnv) startReaders(readers int, missRatio float64) (stop func()) {
	var done atomic.Bool
	var wg sync.WaitGroup
	var reads, failed atomic.Int64
	var firstErr atomic.Value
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
					firstErr.CompareAndSwap(nil, err.Error())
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
		e.readStats = fmt.Sprintf("reads=%d failed=%d firstErr=%v", reads.Load(), failed.Load(), firstErr.Load())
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
		if err := e.upload(true); err != nil {
			stop()
			t.Fatalf("upload %d failed: %v", i, err)
		}
		if s := e.diskStatus(t); s != "" {
			leaked++
			if leaked <= 3 {
				t.Logf("after finished upload %d the node is still marked %q", i, s)
			}
		}
	}
	stop()
	t.Logf("readers: %s", e.readStats)
	if leaked > 0 {
		t.Errorf("%d of %d finished uploads left the processing mark on disk", leaked, uploads)
	}
}

// TestCommitUploadAfterStaleCacheWrite replays the interleaving deterministically: a
// reader missed the shared cache, read the metadata before PrepareUpload wrote it,
// and pushed that older state after PrepareUpload pushed its own.
func TestCommitUploadAfterStaleCacheWrite(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			before := e.attrs(t)

			sessionID := uuid.NewString()
			if err := e.prepare(sessionID, true); err != nil {
				t.Fatal(err)
			}
			e.pushStale(t, before)

			content := []byte(sessionID)
			if err := e.env.Fs.CommitUpload(e.env.Ctx, e.ref, sessionID, storage.UploadSource{
				Body:   io.NopCloser(bytes.NewReader(content)),
				Length: int64(len(content)),
			}); err != nil {
				t.Errorf("CommitUpload failed on a stale cache entry: %v", err)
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
			blobID := e.diskAttr(t, prefixes.BlobIDAttr)
			if err := e.env.Lookup.MetadataBackend().Set(e.env.Ctx, e.path, prefixes.StatusPrefix, []byte(node.ProcessingStatus+blobID)); err != nil {
				t.Fatal(err)
			}

			if err := e.download(); err != nil {
				t.Fatalf("download of a finished upload with a leaked mark failed: %v", err)
			}
			if disk := e.diskStatus(t); disk != "" {
				t.Errorf("leaked mark still on disk: %q", disk)
			}
			if err := e.upload(true); err != nil {
				t.Errorf("next upload failed: %v", err)
			}
		})
	}
}

// TestDownloadAfterStaleProcessingCacheEntry: a reader put the state from before the
// commit cleared the mark into the cache. Disk is clean, reads must be too.
func TestDownloadAfterStaleProcessingCacheEntry(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			stale := e.attrs(t)
			stale[prefixes.StatusPrefix] = []byte(node.ProcessingStatus + string(stale[prefixes.BlobIDAttr]))
			e.pushStale(t, stale)

			if err := e.download(); err != nil {
				t.Fatalf("download failed on a stale cache entry: %v", err)
			}
			if err := e.download(); err != nil {
				t.Errorf("cache still stale after the first read: %v", err)
			}
		})
	}
}

// TestDownloadRevertsUploadThatEndedWithoutBlob: an upload that ended without writing
// its blob, e.g. refused as superseded on a stale cache entry, and whose session is
// gone, left its mark and its blob id on the node. The download restores the version
// before it.
func TestDownloadRevertsUploadThatEndedWithoutBlob(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			before := e.diskAttr(t, prefixes.BlobIDAttr)
			if err := e.prepare(uuid.NewString(), true); err != nil {
				t.Fatal(err)
			}

			if err := e.download(); err != nil {
				t.Fatalf("download of a node whose upload ended without its blob failed: %v", err)
			}
			if got := e.diskAttr(t, prefixes.BlobIDAttr); got != before {
				t.Errorf("the version before the upload was not restored: blob id %q, want %q", got, before)
			}
			if disk := e.diskStatus(t); disk != "" {
				t.Errorf("mark still on disk: %q", disk)
			}
			if err := e.upload(true); err != nil {
				t.Errorf("next upload failed: %v", err)
			}
		})
	}
}

// TestDownloadOfUploadInProgressStaysRefused: while an upload's session exists and its
// blob is not written, the mark is real and reads must keep being refused.
func TestDownloadOfUploadInProgressStaysRefused(t *testing.T) {
	for _, backend := range markRaceBackends {
		t.Run(backend, func(t *testing.T) {
			e := newMarkRaceEnv(t, backend)
			sessionID := uuid.NewString()
			e.keepSession(t, sessionID)
			if err := e.prepare(sessionID, true); err != nil {
				t.Fatal(err)
			}

			err := e.download()
			if _, ok := err.(errtypes.IsResourceProcessing); !ok {
				t.Errorf("expected ResourceProcessing while the upload is in progress, got %v", err)
			}
			if disk := e.diskStatus(t); disk != node.ProcessingStatus+sessionID {
				t.Errorf("mark of the upload in progress changed: %q", disk)
			}
		})
	}
}

// TestDownloadWithoutUploadDirectoryKeepsMark: without the upload directory nothing
// tells whether the upload's session is gone, so its node must not be reverted.
func TestDownloadWithoutUploadDirectoryKeepsMark(t *testing.T) {
	e := newMarkRaceEnv(t, "messagepack")
	sessionID := uuid.NewString()
	if err := e.prepare(sessionID, true); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(e.env.Options.UploadDirectory); err != nil {
		t.Fatal(err)
	}

	err := e.download()
	if _, ok := err.(errtypes.IsResourceProcessing); !ok {
		t.Errorf("expected ResourceProcessing without an upload directory, got %v", err)
	}
	if disk := e.diskStatus(t); disk != node.ProcessingStatus+sessionID {
		t.Errorf("mark changed without an upload directory: %q", disk)
	}
}
