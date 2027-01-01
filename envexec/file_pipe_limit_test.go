package envexec

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/criyle/go-sandbox/runner"
)

func TestPipeTransferLimit(t *testing.T) {
	for _, tt := range []struct {
		name           string
		size           int
		limit, capture Size
		closeReader    bool
	}{
		{"disabled", 21, 0, 0, false},
		{"exact", 32 << 10, 32 << 10, 0, false},
		{"anonymous overflow", 17, 16, 0, false},
		{"overflow after idle", pipeBufferSize + 1, pipeBufferSize, pipeBufferSize, false},
		{"short capture", 1 << 17, 1 << 17, 4, false},
		{"long capture", 1<<17 + 1, 1 << 17, 1 << 18, false},
		{"reader closed", 1<<17 + 1, 1 << 17, 0, true},
		{"large limit", 12, ^Size(0), 0, false},
		{"large capture", 1, 8, ^Size(0), false},
		{"large proxy capture", 1, 0, ^Size(0), false},
		{"large limits", 1, ^Size(0), ^Size(0), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			tr := pipeTransfers{cancel: cancel}
			p := Pipe{TransferLimit: tt.limit, Limit: tt.capture, Proxy: tt.closeReader || tt.capture != 0 && tt.limit == 0}
			if tt.capture != 0 {
				p.Name = "capture"
			}
			r, w, pc, err := tr.connect(2, p, func() (*os.File, error) {
				return os.CreateTemp(t.TempDir(), "capture")
			})
			if err != nil {
				t.Fatal(err)
			}
			if pc != nil {
				defer pc.buffer.Close()
			}
			// The first write after an idle period must still forward the prefix.
			if tt.name == "overflow after idle" {
				time.Sleep(100 * time.Millisecond)
			}
			data := bytes.Repeat([]byte{'x'}, tt.size)
			want := data
			if tt.limit != 0 && tt.limit < Size(len(data)) {
				want = data[:tt.limit]
			}
			if tt.closeReader {
				r.Close()
			}
			written := make(chan error, 1)
			go func() {
				_, err := w.Write(data)
				w.Close()
				written <- err
			}()
			if !tt.closeReader {
				got, err := io.ReadAll(r)
				r.Close()
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("received %d bytes, want %d: %v", len(got), len(want), err)
				}
			}
			if err := <-written; err != nil {
				t.Fatal(err)
			}
			tr.Wait()
			if len(want) < len(data) {
				cause, ok := context.Cause(ctx).(*pipeOverflow)
				if !ok || cause.index != 2 {
					t.Fatalf("wrong cause: %v", context.Cause(ctx))
				}
			} else if err := context.Cause(ctx); err != nil {
				t.Fatal(err)
			}
			if tt.capture != 0 {
				if pc == nil {
					t.Fatal("missing capture")
				}
				if err := collectPipe(*pc, nil, func(*os.File, string) {}, func(e FileError) { t.Error(e) }); err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(pc.buffer.Name())
				want = want[:min(tt.capture, Size(len(want)))]
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("captured %d bytes, want %d: %v", len(got), len(want), err)
				}
			}
		})
	}
}

func TestPipeTransferSetupFailure(t *testing.T) {
	p := Pipe{Out: PipeIndex{Index: 1}, TransferLimit: 4, Name: "capture"}
	q := Pipe{In: PipeIndex{Fd: 1}, Out: PipeIndex{Index: 1, Fd: 1}, Proxy: true, Name: "proxy"}
	for _, activity := range []*PipeActivity{nil, {}} {
		dir := t.TempDir()
		g := Group{
			Cmd:          []*Cmd{{Files: []File{nil, nil, NewFileCollector("out", 8, true)}}, {}},
			Pipes:        []Pipe{p, q, p}, // The third pipe reuses both descriptors.
			NewStoreFile: func() (*os.File, error) { return os.CreateTemp(dir, "out") },
			Activity:     activity,
		}
		if _, err := g.Run(t.Context()); err == nil {
			t.Fatal("expected duplicate pipe error")
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Fatalf("leaked capture after setup error: %v, %v", files, err)
		}
	}
}

func TestPartialCommandSetupFailure(t *testing.T) {
	dir := t.TempDir()
	c := &Cmd{Files: []File{NewFileCollector("out", 8, true), NewFileInput(dir + "/missing")}}
	if _, _, err := prepareCmdFd(c, len(c.Files), func() (*os.File, error) {
		return os.CreateTemp(dir, "out")
	}); err == nil {
		t.Fatal("expected missing input error")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("leaked partial capture: %v, %v", files, err)
	}
}

func TestPipeTransferCaptureFailure(t *testing.T) {
	t.Run("unlimited", func(t *testing.T) {
		testCaptureFailure(t, Pipe{Proxy: true, DisableZeroCopy: true})
	})
	t.Run("limited", func(t *testing.T) {
		testCaptureFailure(t, Pipe{TransferLimit: 1 << 20})
	})
}

func testCaptureFailure(t *testing.T, p Pipe) {
	path := t.TempDir() + "/capture"
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("message"), 1<<15)
	var tr pipeTransfers
	p.Name, p.Limit = "capture", 256
	r, w, pc, err := tr.connect(0, p, func() (*os.File, error) {
		return os.Open(path) // read-only, writes must fail
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	written := make(chan error, 1)
	go func() {
		_, err := w.Write(data)
		w.Close()
		written <- err
	}()
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("forwarded %d of %d bytes: %v", len(got), len(data), err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	c := &Cmd{
		Environment: &pipeWaitProcess{result: RunnerResult{Status: runner.StatusNormal}, onResult: func() {}},
		Waiter:      func(context.Context, Process) bool { return false },
	}
	res, err := runSingle(t.Context(), c, nil, []pipeCollector{*pc}, nil, nil)
	tr.Wait()
	if err != nil || res.Status != StatusFileError || len(res.Files) != 0 || len(res.FileError) != 1 ||
		res.FileError[0].Name != p.Name || res.FileError[0].Type != ErrCopyOutCopyContent {
		t.Fatalf("unexpected result: %+v, %v", res, err)
	}
}

func TestPipeTransferRejectsSameDescriptor(t *testing.T) {
	g := Group{Cmd: []*Cmd{{}}, Pipes: []Pipe{{TransferLimit: 1}}}
	if _, err := countFd(&g); err == nil {
		t.Fatal("expected identical descriptor error")
	}
	g.Pipes[0].TransferLimit = 0
	if _, err := countFd(&g); err != nil {
		t.Fatalf("unlimited pipe validation changed: %v", err)
	}
	g.Cmd = append(g.Cmd, &Cmd{})
	if _, err := countFd(&g); err == nil {
		t.Fatal("a group must not map both pipe ends to one descriptor")
	}
}

type pipeWaitProcess struct {
	stubEnvironment
	Process
	result   RunnerResult
	onResult func()
}

func (p *pipeWaitProcess) Execve(context.Context, ExecveParam) (Process, error) {
	return p, nil
}

func (p *pipeWaitProcess) Result() RunnerResult {
	p.onResult()
	return p.result
}

func TestPipeCancellationReason(t *testing.T) {
	for _, tt := range []struct {
		name          string
		status        runner.Status
		signal        int
		cpu           time.Duration
		timeout, late bool
		want          string
	}{
		{"cancelled", runner.StatusTimeLimitExceeded, 9, 0, false, false, "Group Cancelled"},
		{"independent exit", runner.StatusNonzeroExitStatus, 1, 0, false, false, ""},
		{"segfault", runner.StatusSignalled, 11, 0, false, false, ""},
		{"cpu signal", runner.StatusTimeLimitExceeded, 24, 0, false, false, ""},
		{"cpu exceeded", runner.StatusTimeLimitExceeded, 9, 2 * time.Second, false, false, ""},
		{"watchdog timeout", runner.StatusTimeLimitExceeded, 9, 0, true, false, ""},
		{"late overflow", runner.StatusTimeLimitExceeded, 9, 0, false, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			p := &pipeWaitProcess{
				result:   RunnerResult{Status: tt.status, ExitStatus: tt.signal, Time: tt.cpu},
				onResult: func() { cancel(&pipeOverflow{}) },
			}
			c := &Cmd{Environment: p, TimeLimit: time.Second, Waiter: func(context.Context, Process) bool {
				if !tt.late {
					cancel(&pipeOverflow{})
				}
				return tt.timeout
			}}
			got, err := runSingle(ctx, c, nil, nil, nil, nil)
			want := tt.want
			if want == "" {
				want = convertStatus(tt.status).String()
			}
			if err != nil || got.Status.String() != want {
				t.Fatalf("unexpected result: %+v, %v", got, err)
			}
		})
	}
}

// A positive limit implies a draining proxy, even without an explicit proxy flag.
func TestLimitedProxyAfterReaderExit(t *testing.T) {
	for _, proxy := range []bool{false, true} {
		for _, data := range []string{"ab", "abc"} {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			tr := pipeTransfers{cancel: cancel}
			p := Pipe{Proxy: proxy, TransferLimit: 2, Name: "trace", Limit: 3}
			r, w, pc, err := tr.connect(0, p, func() (*os.File, error) { return os.CreateTemp(t.TempDir(), "trace") })
			if err != nil {
				t.Fatal(err)
			}
			defer pc.buffer.Close()
			r.Close()
			if _, err := w.Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
			w.Close()
			tr.Wait()
			if _, overflow := context.Cause(ctx).(*pipeOverflow); overflow != (len(data) > 2) {
				t.Fatalf("proxy=%v data=%q: %v", proxy, data, context.Cause(ctx))
			}
			if got, err := os.ReadFile(pc.buffer.Name()); err != nil || string(got) != "ab" {
				t.Fatalf("capture=%q: %v", got, err)
			}
		}
	}
}

func TestPipeOverflowAfterIndependentKill(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	p := &pipeWaitProcess{result: RunnerResult{Status: runner.StatusTimeLimitExceeded, ExitStatus: 9, ExitTimeNS: 10}, onResult: func() {}}
	c := &Cmd{Environment: p, Waiter: func(context.Context, Process) bool {
		// The process already exited at t=10, but its waiter observes the overflow first.
		cancel(&pipeOverflow{at: 11})
		return false
	}}
	_, collateral := runSingleWait(ctx, p, c, nil, nil)
	if collateral {
		t.Fatal("independent kill was relabelled as group cancellation")
	}
}

// A byte in the upstream queue does not count until the proxy reads it.
func TestPipeTransferBackpressure(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	tr := pipeTransfers{cancel: cancel}
	src, in := io.Pipe()
	out, dst := io.Pipe()
	defer in.Close()
	defer out.Close()
	tr.Go(func() {
		defer src.Close()
		defer dst.Close()
		tr.forward(1, Pipe{TransferLimit: 2}, src, dst, nil)
	})
	// This synchronous write returns once the proxy has read both bytes.
	if _, err := in.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	extra := make(chan error, 1)
	go func() { _, err := in.Write([]byte("c")); extra <- err }()
	select {
	case <-ctx.Done():
		t.Fatal("cancelled before reading overflow byte")
	case err := <-extra:
		t.Fatalf("read past stalled write: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	got, err := io.ReadAll(out)
	if err != nil || string(got) != "ab" {
		t.Fatalf("forwarded %q: %v", got, err)
	}
	if err := <-extra; err != nil {
		t.Fatal(err)
	}
	tr.Wait()
	if _, ok := context.Cause(ctx).(*pipeOverflow); !ok {
		t.Fatal("missing overflow after resuming")
	}
}

func TestPipeSlowReaderResumes(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	tr := pipeTransfers{cancel: cancel}
	data := bytes.Repeat([]byte("abcd"), 1<<19)
	r, w, _, err := tr.connect(0, Pipe{Out: PipeIndex{Index: 1}, TransferLimit: Size(len(data))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	done := make(chan error, 1)
	go func() {
		_, err := w.Write(data)
		w.Close()
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("writer did not block: %v", err)
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	case <-time.After(350 * time.Millisecond):
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	tr.Wait()
	if !bytes.Equal(got, data) || ctx.Err() != nil {
		t.Fatalf("received %d bytes, cause %v", len(got), context.Cause(ctx))
	}
}
