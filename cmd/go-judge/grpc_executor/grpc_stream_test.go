package grpcexecutor

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/pb"
	"github.com/criyle/go-judge/worker"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type streamWorker struct{ worker.Worker }

func (streamWorker) Execute(_ context.Context, r *worker.Request) <-chan worker.Response {
	ch := make(chan worker.Response, 1)
	ch <- worker.Response{RequestID: r.RequestID}
	return ch
}

func TestExecStreamFinishesWithOpenInput(t *testing.T) {
	client := testExecutorClient(t, New(streamWorker{}, nil, model.RequestConfig{}, zap.NewNop()))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	session, err := client.ExecStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req := pb.Request_builder{RequestID: "one", Cmd: []*pb.Request_CmdType{{}}}.Build()
	if err := session.Send(pb.StreamRequest_builder{ExecRequest: req}.Build()); err != nil {
		t.Fatal(err)
	}
	reply, err := session.Recv()
	if err != nil || reply.GetExecResponse().GetRequestID() != "one" {
		t.Fatalf("response %v: %v", reply, err)
	}
	// The server must finish the RPC even if the client never calls CloseSend.
	if _, err := session.Recv(); err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func (streamWorker) Submit(ctx context.Context, _ *worker.Request) worker.Response {
	return worker.Response{Error: ctx.Err()}
}

func TestExecQueuedCancellation(t *testing.T) {
	server := New(streamWorker{}, nil, model.RequestConfig{}, zap.NewNop())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := server.Exec(ctx, &pb.Request{}); status.Code(err) != codes.Canceled {
		t.Fatalf("canceled RPC: %v", err)
	}
	ctx, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	if _, err := server.Exec(ctx, &pb.Request{}); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("expired RPC: %v", err)
	}
}
