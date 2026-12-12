package profilestore

import (
	"context"
	"sync"
)

// FakeState is an in-memory InstanceState for tests. It keeps a version per
// key as Silo does, and a test can make the next writes conflict or cap the
// number of keys. It is safe for concurrent use.
type FakeState struct {
	mu        sync.Mutex
	values    map[string][]byte
	versions  map[string]int64
	conflicts int // the next this-many writes fail with ErrConflict
	maxKeys   int // 0: no limit
	writes    int
}

// NewFakeState returns an empty fake.
func NewFakeState() *FakeState {
	return &FakeState{values: map[string][]byte{}, versions: map[string]int64{}}
}

// ForceConflicts makes the next n writes fail with ErrConflict, as if
// another Silo server had written the key first.
func (f *FakeState) ForceConflicts(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conflicts = n
}

// SetMaxKeys makes a write of a new key fail with ErrKeyLimit once n keys
// exist. 0 removes the limit.
func (f *FakeState) SetMaxKeys(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.maxKeys = n
}

// Value returns the raw value under key, or nil.
func (f *FakeState) Value(key string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.values[key]...)
}

// Keys returns how many keys hold a value.
func (f *FakeState) Keys() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.values)
}

// Writes returns how many writes succeeded.
func (f *FakeState) Writes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

// Read returns the value under key and its version.
func (f *FakeState) Read(_ context.Context, key string) ([]byte, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.values[key]...), f.versions[key], nil
}

// Write stores value while key is at expectedVersion.
func (f *FakeState) Write(_ context.Context, key string, value []byte, expectedVersion int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conflicts > 0 {
		f.conflicts--
		return 0, ErrConflict
	}
	if f.versions[key] != expectedVersion {
		return 0, ErrConflict
	}
	if _, exists := f.values[key]; !exists && f.maxKeys > 0 && len(f.values) >= f.maxKeys {
		return 0, ErrKeyLimit
	}
	f.values[key] = append([]byte(nil), value...)
	f.versions[key]++
	f.writes++
	return f.versions[key], nil
}
