package envexec

import (
	"io"
	"os"
	"sync"
	"testing"
)

func TestStreamCloseDuringSetup(t *testing.T) {
	for range 50 {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		sf := newSharedFile(r)
		sf.Acquire()
		out := NewFileStreamOut().(*fileStreamOut)
		var wg sync.WaitGroup
		wg.Go(func() { out.start(sf) })
		wg.Go(func() { out.Close() })
		wg.Go(func() { out.Close() })
		wg.Wait()
		w.Close()
		if _, err := r.Stat(); err == nil || sf.count != 0 {
			t.Fatalf("pipe not released exactly once, references: %d", sf.count)
		}
	}
}

func TestStreamFinishPreservesBufferedOutput(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	sf := newSharedFile(r)
	sf.Acquire()
	done := make(chan struct{})
	out := NewFileStreamOutWithDone(done).(*fileStreamOut)
	defer out.Close()
	out.start(sf)
	if _, err := w.WriteString("tail"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	close(done)
	got, err := io.ReadAll(out)
	if err != nil || string(got) != "tail" {
		t.Fatalf("read %q: %v", got, err)
	}
}
