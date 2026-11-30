// Copyright 2026 Michael Bortlik <michael@bortlik.io>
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

package sync

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestKeyedMutexIsExclusivePerKey checks that at most one goroutine holds a key at a time. This is the guarantee the
// space index relies on to let only one writer per index file wait for the file lock.
func TestKeyedMutexIsExclusivePerKey(t *testing.T) {
	// setup
	var m KeyedMutex
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		inside  int
		maxSeen int
	)

	// run: 50 goroutines lock the same key and count how many hold it at the same time
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.Lock("a")
			mu.Lock()
			inside++
			maxSeen = max(maxSeen, inside)
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			inside--
			mu.Unlock()
			m.Unlock("a")
		}()
	}
	wg.Wait()

	// check
	if maxSeen != 1 {
		t.Fatalf("expected at most one holder of a key at a time, saw %d", maxSeen)
	}
}

// TestKeyedMutexKeysAreIndependent checks that a locked key does not block another key, so that writers of different
// index files (for example of different users) do not wait for each other.
func TestKeyedMutexKeysAreIndependent(t *testing.T) {
	// setup
	var m KeyedMutex
	m.Lock("a")
	defer m.Unlock("a")

	// run
	locked := make(chan struct{})
	go func() {
		m.Lock("b")
		m.Unlock("b")
		close(locked)
	}()

	// check
	select {
	case <-locked:
	case <-time.After(time.Second):
		t.Fatal("locking key b waited for key a")
	}
}

// TestKeyedMutexRemovesUnusedKeys checks that no key is left once all goroutines have unlocked it. Otherwise a long
// running process would keep a lock for every key it has ever used, for the space index one per user and per group.
func TestKeyedMutexRemovesUnusedKeys(t *testing.T) {
	// setup
	var m KeyedMutex
	var wg sync.WaitGroup

	// run: 8 goroutines lock and unlock 10 shared keys
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				key := fmt.Sprintf("key-%d", i%10) // the writers share the keys
				m.Lock(key)
				m.Unlock(key)
			}
		}()
	}
	wg.Wait()

	// check
	if n := len(m.locks); n != 0 {
		t.Fatalf("expected no keys left after all locks were released, got %d", n)
	}
}

// TestKeyedMutexUnlockOfUnlockedKeyDoesNothing checks that unlocking a key that is not locked neither panics nor
// leaves a key behind, so that an extra Unlock cannot crash the service.
func TestKeyedMutexUnlockOfUnlockedKeyDoesNothing(t *testing.T) {
	// setup
	var m KeyedMutex
	m.Lock("a")
	m.Unlock("a")

	// run
	m.Unlock("a")
	m.Unlock("never-locked")

	// check: no panic, no key left
	if n := len(m.locks); n != 0 {
		t.Fatalf("expected no keys left, got %d", n)
	}
}
