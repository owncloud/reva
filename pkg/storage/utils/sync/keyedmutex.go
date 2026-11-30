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
	"sync"
)

// KeyedMutex is a mutual exclusion lock per key. Lock and Unlock work like the methods of sync.Mutex, for the given
// key only, except that unlocking a key that is not locked does nothing. Unlike NamedRWMutex, KeyedMutex removes the
// lock of a key as soon as no goroutine holds it or waits for it, so its memory does not grow with the number of
// different keys used over time (for example one key per user).
//
// As with sync.Mutex, a locked key is not associated with a particular goroutine: an extra Unlock after another
// goroutine has locked the key again releases that goroutine's lock.
//
// The zero value is an unlocked KeyedMutex. A KeyedMutex must not be copied after first use.
type KeyedMutex struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	mu   sync.Mutex
	refs int  // goroutines that hold the lock or wait for it, guarded by KeyedMutex.mu
	held bool // whether a goroutine holds the lock, guarded by KeyedMutex.mu
}

// Lock locks key. If key is already locked, Lock blocks until it is unlocked.
func (m *KeyedMutex) Lock(key string) {
	m.mu.Lock()
	if m.locks == nil {
		m.locks = map[string]*keyedLock{}
	}
	l, ok := m.locks[key]
	if !ok {
		l = &keyedLock{}
		m.locks[key] = l
	}
	l.refs++
	m.mu.Unlock()

	l.mu.Lock()

	m.mu.Lock()
	l.held = true
	m.mu.Unlock()
}

// Unlock unlocks key. Unlocking a key that is not locked does nothing.
func (m *KeyedMutex) Unlock(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.locks[key]
	if !ok || !l.held {
		return
	}
	l.held = false
	l.mu.Unlock()
	l.refs--
	if l.refs == 0 {
		delete(m.locks, key)
	}
}
