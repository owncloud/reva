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
	"github.com/rs/zerolog"
	"github.com/shamaton/msgpack/v2"
)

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
	env    *helpers.TestEnv
	ref    *provider.Reference
	path   string
	key    string
	shared cache.FileMetadataCache

	readStats string
}

func newMarkRaceEnv(t *testing.T) *markRaceEnv {
	t.Helper()
	env, err := helpers.NewTestEnv(map[string]interface{}{
		"metadata_backend":   "messagepack",
		"disable_versioning": true, // as on the system storage
		"filemetadatacache":  map[string]interface{}{"cache_store": "memory", "cache_database": uuid.NewString()},
	}, withRealPermissions, withBlobIndex)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(env.Cleanup)

	ref := &provider.Reference{ResourceId: env.SpaceRootRes, Path: "./received.json"}
	if _, err := env.Fs.TouchFile(env.Ctx, ref, false, ""); err != nil {
		t.Fatal(err)
	}
	n, err := env.Lookup.NodeFromResource(env.Ctx, ref)
	if err != nil || !n.Exists {
		t.Fatalf("node not created: %v", err)
	}
	e := &markRaceEnv{
		env:    env,
		ref:    ref,
		path:   n.InternalPath(),
		key:    strings.TrimPrefix(n.InternalPath(), env.Options.Root+"/"),
		shared: cache.GetFileMetadataCache(env.Options.FileMetadataCache),
	}
	if err := e.upload(false); err != nil {
		t.Fatal(err)
	}
	return e
}

// upload runs one complete upload the way the upload coordinator does.
func (e *markRaceEnv) upload(nodeExisted bool) error {
	sessionID := uuid.NewString()
	content := []byte(sessionID)
	if _, err := e.env.Fs.PrepareUpload(e.env.Ctx, e.ref, sessionID, storage.UploadInfo{
		NodeExisted: nodeExisted,
		Size:        int64(len(content)),
	}); err != nil {
		return err
	}
	return e.env.Fs.CommitUpload(e.env.Ctx, e.ref, sessionID, storage.UploadSource{
		Body:   io.NopCloser(bytes.NewReader(content)),
		Length: int64(len(content)),
	})
}

// diskStatus reads the processing mark from the metadata file, bypassing every cache.
func (e *markRaceEnv) diskStatus(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(e.env.Lookup.MetadataBackend().MetadataPath(e.path))
	if err != nil {
		t.Fatal(err)
	}
	attrs := map[string][]byte{}
	if err := msgpack.Unmarshal(raw, &attrs); err != nil {
		t.Fatal(err)
	}
	return string(attrs[prefixes.StatusPrefix])
}

func (e *markRaceEnv) download() error {
	_, rc, err := e.env.Fs.Download(e.env.Ctx, e.ref, func(*provider.ResourceInfo) bool { return true })
	if rc != nil {
		_ = rc.Close()
	}
	return err
}

// startReaders downloads the node concurrently. A fraction of the reads first drops
// the shared cache entry, as an expired TTL or a failed store read does.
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
			for i := 0; i < 200000 && !done.Load(); i++ {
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
		}(seed(r), r)
	}
	return func() {
		done.Store(true)
		wg.Wait()
		e.readStats = fmt.Sprintf("reads=%d failed=%d firstErr=%v", reads.Load(), failed.Load(), firstErr.Load())
	}
}

func seed(r int) int64 { return int64(r) + 1 }

// TestProcessingMarkSurvivesConcurrentCacheMiss: a reader that misses the shared
// metadata cache must not make a finished upload keep its processing mark.
func TestProcessingMarkSurvivesConcurrentCacheMiss(t *testing.T) {
	if testing.Short() {
		t.Skip("concurrency stress test")
	}
	e := newMarkRaceEnv(t)
	stop := e.startReaders(4, 0.2)

	const uploads = 3000
	leaked := 0
	for i := 0; i < uploads; i++ {
		if err := e.upload(true); err != nil {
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
	e := newMarkRaceEnv(t)
	backend := e.env.Lookup.MetadataBackend()

	before, err := backend.All(e.env.Ctx, e.path)
	if err != nil {
		t.Fatal(err)
	}

	sessionID := uuid.NewString()
	content := []byte(sessionID)
	if _, err := e.env.Fs.PrepareUpload(e.env.Ctx, e.ref, sessionID, storage.UploadInfo{
		NodeExisted: true,
		Size:        int64(len(content)),
	}); err != nil {
		t.Fatal(err)
	}

	if err := e.shared.PushToCache(e.key, before); err != nil { // the reader's late push
		t.Fatal(err)
	}

	commitErr := e.env.Fs.CommitUpload(e.env.Ctx, e.ref, sessionID, storage.UploadSource{
		Body:   io.NopCloser(bytes.NewReader(content)),
		Length: int64(len(content)),
	})
	disk := e.diskStatus(t)
	t.Logf("CommitUpload error: %v; mark on disk: %q", commitErr, disk)
	if commitErr != nil {
		t.Errorf("CommitUpload failed on a stale cache entry: %v", commitErr)
	}
	if disk != "" {
		t.Errorf("finished upload left the processing mark on disk: %q", disk)
	}
	if err := e.download(); err != nil {
		t.Errorf("node not readable after the upload finished: %v", err)
	}
}

// diskAttrs reads the node's attributes from the metadata file, bypassing every cache.
func (e *markRaceEnv) diskAttrs(t *testing.T) map[string][]byte {
	t.Helper()
	raw, err := os.ReadFile(e.env.Lookup.MetadataBackend().MetadataPath(e.path))
	if err != nil {
		t.Fatal(err)
	}
	attrs := map[string][]byte{}
	if err := msgpack.Unmarshal(raw, &attrs); err != nil {
		t.Fatal(err)
	}
	return attrs
}

// TestDownloadClearsLeakedProcessingMark: a finished upload whose mark was left behind,
// on disk and in the cache, must not block reads, as its blob is written.
func TestDownloadClearsLeakedProcessingMark(t *testing.T) {
	e := newMarkRaceEnv(t)
	blobID := string(e.diskAttrs(t)[prefixes.BlobIDAttr])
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
}

// TestDownloadAfterStaleProcessingCacheEntry: a reader put the state from before the
// commit cleared the mark into the cache. Disk is clean, reads must be too.
func TestDownloadAfterStaleProcessingCacheEntry(t *testing.T) {
	e := newMarkRaceEnv(t)
	stale := e.diskAttrs(t)
	stale[prefixes.StatusPrefix] = []byte(node.ProcessingStatus + string(stale[prefixes.BlobIDAttr]))
	if err := e.shared.PushToCache(e.key, stale); err != nil {
		t.Fatal(err)
	}

	if err := e.download(); err != nil {
		t.Fatalf("download failed on a stale cache entry: %v", err)
	}
	if err := e.download(); err != nil {
		t.Errorf("cache still stale after the first read: %v", err)
	}
}

// TestDownloadOfUploadInProgressStaysRefused: while an upload's blob is not written,
// the mark is real and reads must keep being refused.
func TestDownloadOfUploadInProgressStaysRefused(t *testing.T) {
	e := newMarkRaceEnv(t)
	sessionID := uuid.NewString()
	if _, err := e.env.Fs.PrepareUpload(e.env.Ctx, e.ref, sessionID, storage.UploadInfo{
		NodeExisted: true,
		Size:        int64(len(sessionID)),
	}); err != nil {
		t.Fatal(err)
	}

	err := e.download()
	if _, ok := err.(errtypes.IsResourceProcessing); !ok {
		t.Errorf("expected ResourceProcessing while the upload is in progress, got %v", err)
	}
	if disk := e.diskStatus(t); disk != node.ProcessingStatus+sessionID {
		t.Errorf("mark of the upload in progress changed: %q", disk)
	}
}
