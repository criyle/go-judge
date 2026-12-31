package envexec

import (
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestIdleWatchErrorDiscardsCapture(t *testing.T) {
	dir := t.TempDir()
	group := Group{
		Cmd:      []*Cmd{{}, {}},
		Pipes:    []Pipe{{In: PipeIndex{Index: 0}, Out: PipeIndex{Index: 1}, Proxy: true, Name: "trace", Limit: 10}},
		Activity: &PipeActivity{fd: -1},
	}
	var capture *os.File
	_, _, err := prepareFds(&group, func() (*os.File, error) {
		var err error
		capture, err = os.CreateTemp(dir, "trace")
		return capture, err
	}, new(pipeTransfers))
	if err == nil || capture == nil {
		t.Fatalf("expected failed watch after opening capture, got %v", err)
	}
	if _, err := os.Stat(capture.Name()); !os.IsNotExist(err) {
		t.Fatalf("capture left behind after failed watch: %v", err)
	}
}

func TestMonitoredPipe(t *testing.T) {
	for _, proxy := range []bool{false, true} {
		var a PipeActivity
		r, w, capture, err := new(pipeTransfers).connect(0, Pipe{Proxy: proxy, Name: "trace", Limit: 1}, func() (*os.File, error) {
			return os.CreateTemp(t.TempDir(), "trace")
		})
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		watchPipes(t, &a, r, w)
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
		if err != nil || string(data) != "abc" || !a.Changed() || a.Changed() {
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
	var a PipeActivity
	watchPipes(t, &a, w)
	if _, err := w.Write([]byte("abc")); err != nil || !a.Changed() || a.Changed() {
		t.Fatal("expected write progress exactly once")
	}
	if _, err := r.Read(make([]byte, 1)); err != nil || !a.Changed() || a.Changed() {
		t.Fatal("expected partial read progress exactly once")
	}
}

func TestIdleTracksWritesWhileRelayBlocked(t *testing.T) {
	src, writer, reader, dst, err := new(pipeTransfers).pipe2()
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
	watchPipes(t, &a, writer, reader)
	new(pipeTransfers).pipeProxy(0, Pipe{DisableZeroCopy: true}, src, dst, nil)
	a.Changed() // establish the baseline with the downstream pipe full

	if _, err := writer.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	// Sample only after the byte has left the upstream pipe.
	deadline := time.Now().Add(time.Second)
	for {
		n, err := unix.IoctlGetInt(int(src.Fd()), unix.TIOCINQ)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 && a.Changed() {
			break
		}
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

func watchPipes(t *testing.T, a *PipeActivity, files ...*os.File) {
	t.Helper()
	if err := a.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.close)
	for _, f := range files {
		if err := a.watch(f); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIdleCancellationResults(t *testing.T) {
	expiry := IdleLimitError{at: 100}
	cmd := &Cmd{TimeLimit: time.Second}
	for _, tc := range []struct {
		at     int64
		status Status
		signal int
		idle   bool
	}{
		{99, StatusAccepted, 0, false},
		{100, StatusSignalled, int(unix.SIGKILL), false},
		{101, StatusAccepted, 0, true},
		{101, StatusSignalled, int(unix.SIGKILL), true},
		{101, StatusSignalled, int(unix.SIGPIPE), true},
		{101, StatusMemoryLimitExceeded, int(unix.SIGKILL), false},
		{101, StatusSignalled, int(unix.SIGSEGV), false},
		{101, StatusNonzeroExitStatus, 42, false},
	} {
		if expiry.cancelled(tc.at, Result{Status: tc.status, ExitStatus: tc.signal}, cmd) != tc.idle {
			t.Errorf("incorrect classification: %+v", tc)
		}
	}
}
