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

package keyedmutex

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestKeyedMutexIsExclusivePerKey checks that at most one goroutine holds a key at a time: the guarantee the space
// index relies on to let only one writer per index file wait for the file lock. 50 goroutines lock the same key and
// count themselves in and out with an atomic counter; a goroutine that does not find the counter at exactly 1 after
// counting itself in, or at exactly 0 after counting itself out, shares the key with another one, so the lock is
// broken.
func TestKeyedMutexIsExclusivePerKey(t *testing.T) {
	// setup
	var m KeyedMutex
	var (
		wg     sync.WaitGroup
		inside atomic.Int32 // goroutines that hold the key right now
	)

	// run: 50 goroutines lock the same key, stay inside for a moment and unlock it
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.Lock("a")
			// check on the way in
			if n := inside.Add(1); n != 1 {
				t.Errorf("expected only this goroutine to hold the key, %d hold it", n)
			}
			time.Sleep(time.Millisecond)
			// check on the way out
			if n := inside.Add(-1); n != 0 {
				t.Errorf("expected no other goroutine to take the key meanwhile, %d hold it", n)
			}
			m.Unlock("a")
		}()
	}
	wg.Wait()

	// TODO: also report how many goroutines held the key at the same time, not only that more than one did. That
	// needs the highest value inside ever reached. Today this would take a CompareAndSwap loop (or a second mutex,
	// which the test should not need besides the one it checks); the review of #868 preferred to wait for the atomic
	// max operations that Go 1.29 is expected to bring (atomic.Int32.Max or similar) and keep the test simple until
	// then. When reva moves to Go 1.29: keep a maxInside counter, update it with the atomic max after each Add(1) and
	// report it in the failure message.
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
	if n := m.Len(); n != 0 {
		t.Fatalf("expected no keys left after all locks were released, got %d", n)
	}
}

// TestKeyedMutexUnlockOfUnlockedKeyPanics checks that unlocking a key that is not locked panics, as sync.Mutex does,
// and leaves no key behind: an extra Unlock is a bug in the caller and has to show up instead of being ignored.
func TestKeyedMutexUnlockOfUnlockedKeyPanics(t *testing.T) {
	// setup
	var m KeyedMutex
	m.Lock("a")
	m.Unlock("a")

	// run and check: both a key that was unlocked already and a key that was never locked panic
	for _, key := range []string{"a", "never-locked"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("expected Unlock of the unlocked key %q to panic", key)
				}
			}()
			m.Unlock(key)
		}()
	}
	if n := m.Len(); n != 0 {
		t.Fatalf("expected no keys left, got %d", n)
	}
}
