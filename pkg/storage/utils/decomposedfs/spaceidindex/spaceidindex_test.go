package spaceidindex_test

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/owncloud/reva/v2/pkg/storage/utils/decomposedfs/spaceidindex"
	"github.com/shamaton/msgpack/v2"
)

const killedWriterEnv = "SPACEIDINDEX_TEST_KILLED_WRITER_DIR"

// newIndex returns an initialized by-type index in dir.
func newIndex(t *testing.T, dir string) *spaceidindex.Index {
	t.Helper()
	idx := spaceidindex.New(dir, "by-type")
	if err := idx.Init(); err != nil {
		t.Fatal(err)
	}
	return idx
}

// TestAddAllRemoveLoad checks the basic operations: Add, AddAll and Remove change the index, and a new Index instance
// loads exactly the remaining entries from disk. It covers the read, change and replace cycle of an update on its own,
// which the other tests rely on.
func TestAddAllRemoveLoad(t *testing.T) {
	// setup
	dir := t.TempDir()
	idx := newIndex(t, dir)

	// run
	if err := idx.Add("project", "a", "../../../spaces/a/nodes/a"); err != nil {
		t.Fatal(err)
	}
	if err := idx.AddAll("project", map[string]string{"b": "../../../spaces/b/nodes/b", "c": "../../../spaces/c/nodes/c"}); err != nil {
		t.Fatal(err)
	}
	if err := idx.Remove("project", "b"); err != nil {
		t.Fatal(err)
	}

	// check
	links, err := newIndex(t, dir).Load("project")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "../../../spaces/a/nodes/a", "c": "../../../spaces/c/nodes/c"}
	if !maps.Equal(links, want) {
		t.Fatalf("expected %v, got %v", want, links)
	}
}

// TestConcurrentWritersKeepAllEntries lets several writers add entries to the same index at the same time. Two
// writers share one Index instance (in-process lock), the other two share a second instance with its own file
// handles, like a second storage driver instance on the same storage (file lock). No entry may get lost: if a lock
// did not exclude a writer, two writers would read the same index and the later one would drop the entries of the
// other.
func TestConcurrentWritersKeepAllEntries(t *testing.T) {
	// setup
	const writers, entries = 4, 50
	dir := t.TempDir()
	indexes := []*spaceidindex.Index{newIndex(t, dir), spaceidindex.New(dir, "by-type")}

	// run
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			idx := indexes[w%len(indexes)]
			for i := 0; i < entries && errs[w] == nil; i++ {
				errs[w] = idx.Add("project", fmt.Sprintf("w%d-%d", w, i), "target")
			}
		}()
	}
	wg.Wait()

	// check
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	links, err := newIndex(t, dir).Load("project")
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	for w := 0; w < writers; w++ {
		for i := 0; i < entries; i++ {
			if _, ok := links[fmt.Sprintf("w%d-%d", w, i)]; !ok {
				missing = append(missing, fmt.Sprintf("w%d-%d", w, i))
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("expected all %d entries in the index, %d are missing: %v", writers*entries, len(missing), missing)
	}
}

// TestIndexFileIsReplacedNotChanged checks that an update replaces the index file instead of changing it in place,
// so that a reader never sees an empty or partial index, at whatever moment it reads.
//
// Why checking before and after an update is enough: on Unix a path (directory entry) refers to a file (inode),
// which holds the contents. Opening the path gives the reader a file descriptor for that one file, and the reader
// keeps reading that file even if the path is changed afterwards. An update writes the new index into a temporary
// file in the same directory and renames it over the index path. rename changes the path in one atomic step and
// leaves the old file as it is; its contents are freed only when the last file descriptor for it is closed. So a
// reader that opened the index before the rename reads the complete old index, and a reader that opens it after
// the rename gets the complete new one.
//
// The test therefore keeps the index file open across an update and checks afterwards that the path refers to a
// different file than before (os.SameFile compares device and inode on Unix) and that the file opened before still
// holds the complete old index.
//
// This relies on an atomic rename(2) and holds on local file systems and CephFS; renameio, which writes the index,
// notes that it does not hold for NFS with several clients. References:
//   - POSIX rename: https://pubs.opengroup.org/onlinepubs/9799919799/functions/rename.html
//   - POSIX unlink (contents kept while the file is open): https://pubs.opengroup.org/onlinepubs/9799919799/functions/unlink.html
//   - Linux rename(2): https://man7.org/linux/man-pages/man2/rename.2.html
//   - renameio: https://pkg.go.dev/github.com/google/renameio/v2
func TestIndexFileIsReplacedNotChanged(t *testing.T) {
	// setup: an index with one entry, opened by a reader that has not read it yet
	dir := t.TempDir()
	idx := newIndex(t, dir)
	if err := idx.Add("project", "first", "target"); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(dir, "by-type", "project.mpk")
	before, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	// run: an update while the reader holds the file
	if err := idx.Add("project", "second", "target"); err != nil {
		t.Fatal(err)
	}

	// check 1: the path refers to a new file, so the update did not write into the file the reader holds
	after, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Errorf("expected the update to replace the index file, it changed the file in place")
	}

	// check 2: the reader still reads the complete old index from the file it opened before the update
	b, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	old := map[string]string{}
	if err := msgpack.Unmarshal(b, &old); err != nil {
		t.Errorf("expected the reader to read a complete index, it could not be parsed: %v", err)
	} else if want := map[string]string{"first": "target"}; !maps.Equal(old, want) {
		t.Errorf("expected the reader to read the old index %v, got %v", want, old)
	}

	// check 3: a reader that opens the index after the update gets the complete new index
	links, err := newIndex(t, dir).Load("project")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"first": "target", "second": "target"}; !maps.Equal(links, want) {
		t.Errorf("expected the new index %v after the update, got %v", want, links)
	}
}

// TestIndexSurvivesKilledWriter kills a process with SIGKILL while it updates the index, like an OOM kill or a pod
// killed after its grace period. Afterwards the index has to be readable and hold all entries written before.
//
// The writer process is the test binary itself, started again with only TestHelperKilledWriter (the usual Go
// pattern for helper processes); a process that can be killed is the only way to check what a crash in the middle of
// an update leaves on disk.
func TestIndexSurvivesKilledWriter(t *testing.T) {
	// setup
	const prefilled = 5000
	kills := 20
	if testing.Short() {
		kills = 5
	}
	dir := t.TempDir()
	want := make(map[string]string, prefilled)
	for i := 0; i < prefilled; i++ {
		want[fmt.Sprintf("pre-%d", i)] = "target"
	}
	if err := newIndex(t, dir).AddAll("project", want); err != nil {
		t.Fatal(err)
	}

	links := map[string]string{}
	for kill := 1; kill <= kills; kill++ {
		// run (once per kill)
		killWriterWhileWriting(t, dir)

		// check (once per kill)
		var err error
		links, err = spaceidindex.New(dir, "by-type").Load("project")
		if err != nil {
			t.Fatalf("kill %d: expected a readable index, got %v", kill, err)
		}
		found := 0
		for k := range want {
			if _, ok := links[k]; ok {
				found++
			}
		}
		if found != prefilled {
			t.Fatalf("kill %d: expected all %d entries written before the kill, found %d", kill, prefilled, found)
		}
	}
	// check: the kills only tell something if the writer processes were updating the index
	if len(links) == prefilled {
		t.Fatalf("expected the writer processes to add entries before they were killed, they added none")
	}
}

// killWriterWhileWriting starts a writer process on the index in dir, lets it add entries for 200 to 600 ms and
// kills it with SIGKILL.
func killWriterWhileWriting(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHelperKilledWriter$")
	cmd.Env = append(os.Environ(), killedWriterEnv+"="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200*time.Millisecond + rand.N(400*time.Millisecond))
	// a writer that already ended by itself failed; the test notices it when the writers added no entries
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Fatal(err)
	}
	_ = cmd.Wait()
}

// TestHelperKilledWriter is the writer process of TestIndexSurvivesKilledWriter: it adds entries until it is killed.
// It does nothing when run directly.
func TestHelperKilledWriter(t *testing.T) {
	dir := os.Getenv(killedWriterEnv)
	if dir == "" {
		t.Skip("writer process of TestIndexSurvivesKilledWriter")
	}
	idx := spaceidindex.New(dir, "by-type")
	for i := 0; ; i++ {
		if err := idx.Add("project", fmt.Sprintf("writer-%d-%d", os.Getpid(), i), "target"); err != nil {
			t.Fatal(err)
		}
	}
}
