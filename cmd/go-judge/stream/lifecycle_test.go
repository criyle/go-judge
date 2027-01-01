package stream

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/worker"
	"go.uber.org/zap"
)

type session struct {
	first *Request
	recv  func() (*Request, error)
	send  func(Response) error
}

func (s *session) Recv() (*Request, error) {
	if s.first != nil {
		r := s.first
		s.first = nil
		return r, nil
	}
	return s.recv()
}
func (s *session) Send(r Response) error { return s.send(r) }

type interactiveWorker struct {
	worker.Worker
	execute func(context.Context, *worker.Request) <-chan worker.Response
}

func (w interactiveWorker) Execute(ctx context.Context, r *worker.Request) <-chan worker.Response {
	return w.execute(ctx, r)
}

func TestStartFinishesWithoutClientHalfClose(t *testing.T) {
	for _, withOutput := range []bool{false, true} {
		name := "normal"
		if withOutput {
			name = "failed before pipe setup"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := &model.Request{Cmd: []model.Cmd{{Args: []string{"/bin/true"}}}}
			var result worker.Response
			if withOutput {
				req.Cmd[0].Files = []*model.CmdFile{{StreamOut: true}}
				result.Error = errors.New("setup failed")
			}
			reading := make(chan struct{})
			s := &session{first: &Request{Request: req}, recv: func() (*Request, error) {
				close(reading)
				<-ctx.Done()
				return nil, io.EOF
			}, send: func(r Response) error {
				if r.Response == nil || (withOutput && r.Response.ErrorMsg != "setup failed") {
					return errors.New("missing final response or error")
				}
				return nil
			}}
			w := interactiveWorker{execute: func(context.Context, *worker.Request) <-chan worker.Response {
				<-reading
				ch := make(chan worker.Response, 1)
				ch <- result
				return ch
			}}
			done := make(chan error, 1)
			go func() { done <- Start(ctx, s, w, model.RequestConfig{}, zap.NewNop()) }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("waiting for client input after worker finished")
			}
		})
	}
}

func TestCancelWhileInputBlocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	// No pipe is installed. Writing the first input blocks until cleanup.
	frames := []*Request{{Input: &InputRequest{Content: []byte("input")}}, {Cancel: &struct{}{}}}
	s := &session{
		first: &Request{Request: &model.Request{Cmd: []model.Cmd{{Files: []*model.CmdFile{{StreamIn: true}}}}}},
		recv: func() (*Request, error) {
			f := frames[0]
			frames = frames[1:]
			return f, nil
		},
		send: func(r Response) error { return nil },
	}
	w := interactiveWorker{execute: func(exec context.Context, _ *worker.Request) <-chan worker.Response {
		ch := make(chan worker.Response, 1)
		go func() { <-exec.Done(); ch <- worker.Response{} }()
		return ch
	}}
	if err := Start(ctx, s, w, model.RequestConfig{}, zap.NewNop()); err != nil || ctx.Err() != nil {
		t.Fatalf("cancel did not interrupt the blocked input: %v %v", err, ctx.Err())
	}
}
