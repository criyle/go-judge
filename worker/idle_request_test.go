package worker

import (
	"errors"
	"testing"
	"time"
)

func TestIdleLimitPreflight(t *testing.T) {
	w := New(Config{})
	r := &Request{
		RequestID: "preflight",
		IdleLimit: time.Second,
		Cmd:       []Cmd{{}, {}},
	}
	// A missing mapping must be rejected before accessing the queue.
	for _, result := range []Response{w.Submit(t.Context(), r), <-w.Execute(t.Context(), r)} {
		if !errors.Is(result.Error, ErrInvalidIdleLimit) || result.RequestID != r.RequestID {
			t.Errorf("unexpected preflight error %v for %q", result.Error, result.RequestID)
		}
	}
	// A valid request must reach the queue on every platform.
	r.PipeMapping = []PipeMap{{In: PipeIndex{Fd: 1}, Out: PipeIndex{Index: 1}}}
	if result := w.Submit(t.Context(), r); !errors.Is(result.Error, ErrNotStarted) {
		t.Fatalf("valid request rejected before enqueue: %v", result.Error)
	}
}
