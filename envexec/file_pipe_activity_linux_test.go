package envexec

import (
	"io"
	"os"
	"testing"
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
