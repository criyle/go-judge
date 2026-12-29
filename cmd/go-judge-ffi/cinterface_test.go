//go:build cgo

package main

import (
	"os"
	"testing"

	"github.com/criyle/go-judge/filestore"
)

type closedFileStore struct{ filestore.FileStore }

func (s closedFileStore) New() (*os.File, error) {
	f, err := s.FileStore.New()
	if err != nil {
		return nil, err
	}
	return f, f.Close()
}

func TestFileAddWriteFailure(t *testing.T) {
	old := fs
	t.Cleanup(func() { fs = old })
	fs = closedFileStore{filestore.NewFileLocalStore(t.TempDir())}
	// Even an empty upload must fail when the file is already closed.
	if FileAdd(nil, 0, nil) != nil {
		t.Fatal("expected upload failure")
	}
	if files := fs.List(); len(files) != 0 {
		t.Fatalf("leftover files: %v", files)
	}
}
