package worker

import (
	"errors"
	"testing"
	"time"
)

func TestIdleLimitPreflight(t *testing.T) {
	w := New(Config{DisableIdleLimit: true})
	r := &Request{
		RequestID:   "preflight",
		IdleLimit:   time.Second,
		Cmd:         []Cmd{{}, {}},
		PipeMapping: []PipeMap{{In: PipeIndex{Fd: 1}}},
	}
	for _, test := range []struct {
		name string
		out  PipeIndex
		want error
	}{
		{"unavailable", PipeIndex{Index: 1}, ErrIdleLimitUnavailable},
		{"invalid", PipeIndex{Fd: 1}, ErrInvalidIdleLimit},
	} {
		t.Run(test.name, func(t *testing.T) {
			r.PipeMapping[0].Out = test.out
			// Preflight must reject the request before accessing the queue.
			queued, _ := w.Submit(t.Context(), r)
			for _, result := range []Response{<-queued, <-w.Execute(t.Context(), r)} {
				if !errors.Is(result.Error, test.want) || result.RequestID != r.RequestID {
					t.Errorf("got %v for %q, want %v for %q", result.Error, result.RequestID, test.want, r.RequestID)
				}
			}
		})
	}
}
