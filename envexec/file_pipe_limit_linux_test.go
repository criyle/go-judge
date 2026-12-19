package envexec

import (
	"context"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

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
		tr.forward(1, Pipe{TransferLimit: 2}, src, w, nil)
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
