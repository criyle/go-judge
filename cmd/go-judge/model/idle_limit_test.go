package model

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestIdleLimitMinimum(t *testing.T) {
	for _, configured := range []time.Duration{0, 25 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond} {
		t.Run(configured.String(), func(t *testing.T) {
			cfg := RequestConfig{TickInterval: configured}
			minimum := configured
			if minimum == 0 {
				minimum = 100 * time.Millisecond
			}
			req := &Request{Cmd: []Cmd{{}, {}}, PipeMapping: []PipeMap{{Out: PipeIndex{Index: 1}}}}
			for _, limit := range []time.Duration{0, minimum - 1, minimum, minimum + 1} {
				req.IdleLimit = uint64(limit)
				got, err := ConvertRequest(req, cfg)
				if limit > 0 && limit < minimum {
					if got != nil || !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), minimum.String()) {
						t.Errorf("limit %v: expected minimum %v, got %v", limit, minimum, err)
					}
				} else if err != nil || got == nil || got.IdleLimit != limit {
					t.Errorf("limit %v: got %+v, %v", limit, got, err)
				}
			}
		})
	}
}

func TestIdleLimitValidation(t *testing.T) {
	pipe := []PipeMap{{In: PipeIndex{Fd: 1}, Out: PipeIndex{Index: 1}}}
	for _, req := range []Request{
		{Cmd: []Cmd{{}, {}}, PipeMapping: pipe, IdleLimit: math.MaxInt64 + 1},
		{Cmd: []Cmd{{}, {}}, IdleLimit: uint64(time.Second)},
		{Cmd: []Cmd{{}}, PipeMapping: []PipeMap{{In: PipeIndex{Fd: 1}}}, IdleLimit: uint64(time.Second)},
	} {
		if _, err := ConvertRequest(&req, RequestConfig{}); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "idleLimit") {
			t.Errorf("expected invalid idle limit for %+v, got %v", req, err)
		}
	}
}
