package worker

import (
	"errors"
	"strings"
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

func TestIdleLimitMinimum(t *testing.T) {
	for _, tc := range []struct {
		configured, interval time.Duration
	}{
		{0, defaultTickInterval},
		{defaultTickInterval, defaultTickInterval},
		{25 * time.Millisecond, 25 * time.Millisecond},
		{250 * time.Millisecond, 250 * time.Millisecond},
	} {
		t.Run(tc.configured.String(), func(t *testing.T) {
			w := New(Config{TimeLimitTickInterval: tc.configured})
			req := &Request{
				Cmd:         []Cmd{{}, {}},
				PipeMapping: []PipeMap{{In: PipeIndex{Fd: 1}, Out: PipeIndex{Index: 1}}},
			}
			for _, limit := range []time.Duration{0, tc.interval - 1, tc.interval, tc.interval + 1} {
				req.IdleLimit = limit
				err := w.Submit(t.Context(), req).Error
				if limit > 0 && limit < tc.interval {
					if check := req.ValidateIdleLimit(tc.configured); !errors.Is(check, ErrInvalidIdleLimit) {
						t.Errorf("limit %v: stream preflight returned %v", limit, check)
					}
					if !errors.Is(err, ErrInvalidIdleLimit) || !strings.Contains(err.Error(), tc.interval.String()) {
						t.Errorf("limit %v: expected minimum %v, got %v", limit, tc.interval, err)
					}
				} else if !errors.Is(err, ErrNotStarted) {
					t.Errorf("limit %v: expected to reach queue, got %v", limit, err)
				}
			}
		})
	}
}
