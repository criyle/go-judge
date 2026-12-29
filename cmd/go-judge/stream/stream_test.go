package stream

import (
	"context"
	"sync"
	"testing"

	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/worker"
)

type recordingStream struct {
	mu    sync.Mutex
	sends []Response
}

func (r *recordingStream) Send(resp Response) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sends = append(r.sends, resp)
	return nil
}

func (*recordingStream) Recv() (*Request, error) {
	return nil, nil
}

func TestSendLoopDrainsOutputBeforeFinalResponse(t *testing.T) {
	s := &recordingStream{}
	outCh := make(chan *OutputResponse)

	rtCh := make(chan worker.Response, 1)
	errCh := make(chan error, 1)

	rtCh <- worker.Response{
		Results: []worker.Result{{
			Status: envexec.StatusAccepted,
		}},
	}

	go func() {
		result, err := sendLoop(context.Background(), s, outCh, rtCh, make(chan struct{}))
		if err == nil && result.Results[0].Status != envexec.StatusAccepted {
			t.Error("wrong final result")
		}
		errCh <- err
	}()

	outCh <- &OutputResponse{Index: 0, Fd: 1, Content: []byte("tail")}
	close(outCh)

	if err := <-errCh; err != nil {
		t.Fatalf("sendLoop returned error: %v", err)
	}

	if len(s.sends) != 1 {
		t.Fatalf("expected one output, got %d", len(s.sends))
	}
	if s.sends[0].Output == nil || string(s.sends[0].Output.Content) != "tail" {
		t.Fatalf("expected output frame first, got %#v", s.sends[0])
	}
}
