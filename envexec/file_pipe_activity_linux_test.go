package envexec

import (
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestMonitoredPipe(t *testing.T) {
	for _, proxy := range []bool{false, true} {
		var a PipeActivity
		r, w, capture, err := pipe(Pipe{Activity: &a, Proxy: proxy, Name: "trace", Limit: 1}, func() (*os.File, error) {
			return os.CreateTemp(t.TempDir(), "trace")
		})
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		if proxy != (capture != nil) {
			t.Fatalf("unexpected capture with proxy=%v", proxy)
		}
		if _, err := w.Write([]byte("abc")); err != nil {
			t.Fatal(err)
		}
		w.Close()
		if capture != nil {
			<-capture.done
			defer capture.buffer.Close()
			data, err := os.ReadFile(capture.buffer.Name())
			if err != nil || string(data) != "a" {
				t.Fatalf("capture = %q, err = %v", data, err)
			}
		}
		data, err := io.ReadAll(r)
		if err != nil || string(data) != "abc" || a.written.Load() != 3 || !a.Changed() || a.Changed() {
			t.Fatalf("forwarding or accounting failed: %q, %v", data, err)
		}
	}
}

func TestIdleTracksBufferedRead(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	a := PipeActivity{dst: w}
	if _, err := a.Write([]byte("abc")); err != nil || !a.Changed() || a.Changed() {
		t.Fatal("expected write progress exactly once")
	}
	if _, err := r.Read(make([]byte, 1)); err != nil || !a.Changed() || a.Changed() {
		t.Fatal("expected partial read progress exactly once")
	}
}

func TestIdleTracksWritesWhileRelayBlocked(t *testing.T) {
	src, writer, reader, dst, err := pipe2()
	if err != nil {
		t.Fatal(err)
	}
	defer closeFiles(src, writer, reader, dst)

	// Fill the downstream pipe so the relay blocks on its first write.
	size, err := unix.FcntlInt(reader.Fd(), unix.F_SETPIPE_SZ, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	var a PipeActivity
	pipeProxy(Pipe{Activity: &a}, src, dst, nil)
	a.Changed() // establish the baseline with the downstream pipe full

	if _, err := writer.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	// Sample only after the byte has left the upstream pipe.
	deadline := time.Now().Add(time.Second)
	for queuedBytes(src) != 0 || !a.Changed() {
		if time.Now().After(deadline) {
			t.Error("missed the byte held by the blocked relay")
			break
		}
		time.Sleep(time.Millisecond)
	}
	for i := range 3 {
		if _, err := writer.Write([]byte("b")); err != nil {
			t.Fatal(err)
		}
		if !a.Changed() || a.Changed() {
			t.Errorf("expected upstream write %d to register exactly once", i+1)
		}
	}
	writer.Close()
	data, err := io.ReadAll(reader)
	if err != nil || len(data) != size+4 || string(data[size:]) != "abbb" {
		t.Fatalf("unexpected data after unblocking: len=%d, err=%v", len(data), err)
	}
}
