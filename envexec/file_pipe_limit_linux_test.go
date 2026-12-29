package envexec

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestPipeOverflowWhileReceiverBlocked(t *testing.T) {
	t.Run("queued", func(t *testing.T) { checkBlockedOverflow(t, "ab") })
	t.Run("already read", func(t *testing.T) { checkBlockedOverflow(t, "abc") })
}

func checkBlockedOverflow(t *testing.T, initial string) {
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

	// Fill the downstream pipe so forwarding cannot finish. Check both sides
	// of the boundary before and during a stalled write.
	size, err := unix.FcntlInt(r.Fd(), unix.F_GETPIPE_SZ, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Write([]byte(initial)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	tr.Go(func() {
		defer close(done)
		tr.forward(1, Pipe{TransferLimit: 2}, src, w, nil)
	})
	if initial == "ab" {
		select {
		case <-ctx.Done():
			t.Fatal("exact limit reported as overflow")
		case <-time.After(150 * time.Millisecond):
		}
		if _, err := in.Write([]byte("c")); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-ctx.Done():
		if cause, ok := context.Cause(ctx).(*pipeOverflow); !ok || cause.index != 1 {
			t.Fatalf("unexpected cancellation: %v", context.Cause(ctx))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked write hid overflow")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("relay still blocked after overflow")
	}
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

func TestPipeQueuedBytes(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	defer r.Close()
	if _, err = w.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if n, err := pipeQueuedBytes(r); err != nil || n != 3 {
		t.Fatalf("queued=%d: %v", n, err)
	}
	r.Close()
	if _, err := pipeQueuedBytes(r); err == nil {
		t.Fatal("query on closed pipe succeeded")
	}
}
