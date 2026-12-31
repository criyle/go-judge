package filestore

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

type countingStore struct {
	FileStore
	closes int
	err    error
}

func (s *countingStore) Close() error {
	s.closes++
	return s.err
}

func TestTimeoutCloseIsIdempotent(t *testing.T) {
	store := &countingStore{err: errors.New("close failed")}
	fs := NewTimeout(store, time.Hour, time.Minute)
	for range 2 {
		if err := fs.Close(); err != store.err {
			t.Fatalf("Close returned %v, want %v", err, store.err)
		}
	}
	if store.closes != 1 {
		t.Fatalf("underlying Close called %d times", store.closes)
	}
}

func TestTimeoutAddRefreshesExistingFile(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		store := NewFileLocalStore(dir)
		fs := NewTimeout(store, 10*time.Second, time.Second)
		defer fs.Close()
		add := func(path, name string) string {
			t.Helper()
			id, err := fs.Add(name, path)
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		newPath := func() string {
			t.Helper()
			f, err := fs.New()
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			return f.Name()
		}
		path := newPath()
		id := add(path, "first")
		time.Sleep(time.Second)
		other := add(newPath(), "other")
		time.Sleep(4 * time.Second)
		if add(path, "refreshed") != id {
			t.Fatal("changed file ID")
		}
		time.Sleep(8 * time.Second)
		synctest.Wait()
		// Inspect the underlying store without renewing the timeout.
		if name, f := store.Get(id); f == nil || name != "refreshed" {
			t.Fatal("refreshed file expired early")
		}
		if _, f := store.Get(other); f != nil {
			t.Fatal("unrelated file did not expire")
		}
		time.Sleep(4 * time.Second)
		synctest.Wait()
		if _, f := store.Get(id); f != nil {
			t.Fatal("refreshed file did not expire")
		}
	})
}
