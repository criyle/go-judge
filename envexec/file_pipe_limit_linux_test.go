package envexec

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestPipeLimitAccountsForQueuedBytesAtExit(t *testing.T) {
	for _, data := range []string{"ab", "abc"} {
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		tr := pipeTransfers{cancel: cancel}
		r, w, pc, err := tr.connect(0, Pipe{Out: PipeIndex{Index: 1}, TransferLimit: 2, Name: "trace", Limit: 3}, func() (*os.File, error) {
			return os.CreateTemp(t.TempDir(), "trace")
		})
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		defer pc.buffer.Close()
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		tr.inputs[1][0]()
		tr.Wait()
		_, overflow := context.Cause(ctx).(*pipeOverflow)
		if overflow != (len(data) > 2) {
			t.Fatalf("data=%q: unexpected cause %v", data, context.Cause(ctx))
		}
		if err := pc.finish(); err != nil {
			t.Fatal(err)
		}
		if captured, err := os.ReadFile(pc.buffer.Name()); err != nil || string(captured) != "ab" {
			t.Fatalf("capture=%q, err=%v", captured, err)
		}
	}
}

// A single blocked write may return a short count when its reader exits.
// Capture exactly that prefix without letting the writer resume.
func TestPipeCaptureAtReceiverExit(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	tr := pipeTransfers{cancel: cancel}
	p := Pipe{Out: PipeIndex{Index: 1}, TransferLimit: 1 << 24, Name: "trace", Limit: 1 << 24}
	r, w, pc, err := tr.connect(0, p, func() (*os.File, error) {
		return os.CreateTemp(t.TempDir(), "trace")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	defer pc.buffer.Close()

	down, err := unix.FcntlInt(r.Fd(), unix.F_GETPIPE_SZ, 0)
	if err != nil {
		t.Fatal(err)
	}
	up, err := unix.FcntlInt(w.Fd(), unix.F_GETPIPE_SZ, 0)
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("abc"), up+down+32768)
	written := make(chan int, 1)
	go func() {
		n, err := unix.Write(int(w.Fd()), data)
		if err != nil {
			t.Errorf("write: %v", err)
		}
		written <- n
	}()
	timeout := time.Now().Add(3 * time.Second)
	for queuedBytes(w) != Size(up) || queuedBytes(r) != Size(down) {
		if time.Now().After(timeout) {
			t.Fatal("relay did not reach backpressure")
		}
		runtime.Gosched()
	}
	r.Close()
	runtime.Gosched()
	tr.inputs[1][0]()
	tr.Wait()
	if err := context.Cause(ctx); err != nil {
		t.Fatal(err)
	}
	want := <-written
	if err := pc.finish(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(pc.buffer.Name())
	if err != nil || want <= 0 || !bytes.Equal(got, data[:want]) {
		t.Fatalf("captured %d bytes, writer completed %d: %v", len(got), want, err)
	}
}

func TestPipeLimitConcurrentFinalWrite(t *testing.T) {
	for _, name := range []string{"", "trace"} {
		for range 32 {
			ctx, cancel := context.WithCancelCause(t.Context())
			tr := pipeTransfers{cancel: cancel}
			p := Pipe{Out: PipeIndex{Index: 1}, TransferLimit: 1, Name: name, Limit: 1}
			r, w, pc, err := tr.connect(0, p, func() (*os.File, error) {
				return os.CreateTemp(t.TempDir(), "trace")
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte("a")); err != nil {
				t.Fatal(err)
			}
			// Either EPIPE or a successful extra byte is valid. Only the
			// latter must cancel the group, including during capture.
			done := make(chan struct{})
			go func() {
				tr.inputs[1][0]()
				close(done)
			}()
			runtime.Gosched()
			n, err := w.Write([]byte("b"))
			<-done
			tr.Wait()
			r.Close()
			w.Close()
			if pc != nil {
				if err := pc.finish(); err != nil {
					t.Fatal(err)
				}
				pc.buffer.Close()
			}
			_, overflow := context.Cause(ctx).(*pipeOverflow)
			cancel(nil)
			if (err != nil && !errors.Is(err, unix.EPIPE)) || overflow != (n == 1) {
				t.Fatalf("name=%q: wrote %d, err=%v, overflow=%v", name, n, err, overflow)
			}
		}
	}
}

func TestPipeOverflowWhileReceiverBlocked(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	tr := pipeTransfers{cancel: cancel}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	src, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	defer in.Close()

	// Fill the downstream pipe so forwarding cannot finish. Only the queued
	// byte in the upstream pipe can reveal the overflow.
	size, err := unix.FcntlInt(r.Fd(), unix.F_GETPIPE_SZ, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	tr.Go(func() {
		tr.forward(1, Pipe{TransferLimit: 2}, relayFiles{src: src, writer: in, dst: w}, nil)
	})
	select {
	case <-ctx.Done():
		t.Fatal("exact limit reported as overflow")
	case <-time.After(150 * time.Millisecond):
	}
	if _, err := in.Write([]byte("c")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		if cause, ok := context.Cause(ctx).(*pipeOverflow); !ok || cause.index != 1 {
			t.Fatalf("unexpected cancellation: %v", context.Cause(ctx))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked write hid overflow")
	}
	tr.Wait()
}

// A slow reader may legitimately pause across several overflow checks.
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
