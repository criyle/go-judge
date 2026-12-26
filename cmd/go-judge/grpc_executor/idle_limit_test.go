package grpcexecutor

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"testing"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/env/pool"
	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/pb"
	"github.com/criyle/go-judge/worker"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestIdleLimit(t *testing.T) {
	var req model.Request
	if err := json.Unmarshal([]byte(`{"cmd":[{},{}],"pipeMapping":[{"in":{"fd":1},"out":{"index":1}}],"idleLimit":5000000}`), &req); err != nil {
		t.Fatal(err)
	}
	check := func(r *worker.Request, err error) {
		t.Helper()
		if err != nil || r.IdleLimit != 5*time.Millisecond {
			t.Fatalf("incorrect idle limit: %+v, %v", r, err)
		}
	}
	check(model.ConvertRequest(&req, nil))
	pipe := pb.Request_PipeMap_builder{
		In:  pb.Request_PipeMap_PipeIndex_builder{Fd: 1}.Build(),
		Out: pb.Request_PipeMap_PipeIndex_builder{Index: 1}.Build(),
	}.Build()
	rpc := pb.Request_builder{
		Cmd:         []*pb.Request_CmdType{{}, {}},
		PipeMapping: []*pb.Request_PipeMap{pipe},
		IdleLimit:   5000000,
	}.Build()
	check(convertPBRequest(rpc, nil))
	check(model.ConvertRequest(convertPBStreamRequest(rpc), nil))

	rpc.SetIdleLimit(math.MaxInt64 + 1)
	if _, err := convertPBRequest(rpc, nil); err == nil {
		t.Fatal("accepted overflowing idleLimit")
	}
	if _, err := model.ConvertRequest(convertPBStreamRequest(rpc), nil); err == nil {
		t.Fatal("accepted overflowing stream idleLimit")
	}
	rpc.SetIdleLimit(1)
	pipe.SetOut(pipe.GetIn())
	if _, err := convertPBRequest(rpc, nil); err == nil {
		t.Fatal("accepted a pipe with identical endpoints")
	}
	rpc.SetPipeMapping(nil)
	if _, err := convertPBRequest(rpc, nil); err == nil {
		t.Fatal("accepted idleLimit without pipes")
	}
	rpc.SetIdleLimit(0)
	if _, err := convertPBRequest(rpc, nil); err != nil {
		t.Fatal(err)
	}
}

type idleExecStream struct {
	pb.Executor_ExecStreamServer
	ctx   context.Context
	req   *pb.Request
	reads int
	sent  bool
}

func (s *idleExecStream) Context() context.Context { return s.ctx }

func (s *idleExecStream) Recv() (*pb.StreamRequest, error) {
	s.reads++
	if s.reads > 1 {
		return nil, io.EOF
	}
	return pb.StreamRequest_builder{ExecRequest: s.req}.Build(), nil
}

func (s *idleExecStream) Send(*pb.StreamResponse) error {
	s.sent = true
	return nil
}

func TestExecStreamRejectsIdleLimitBeforeIO(t *testing.T) {
	w := worker.New(worker.Config{DisableIdleLimit: true, Parallelism: 1, EnvironmentPool: pool.NewPool(nil)})
	w.Start()
	defer w.Shutdown()
	server := New(w, nil, nil, zap.NewNop())
	pipe := pb.Request_PipeMap_builder{
		In:  pb.Request_PipeMap_PipeIndex_builder{Fd: 2}.Build(),
		Out: pb.Request_PipeMap_PipeIndex_builder{Index: 1}.Build(),
	}.Build()
	for _, tc := range []struct {
		name      string
		limit     uint64
		pipe      *pb.Request_PipeMap
		streamOut bool
		want      codes.Code
	}{
		{"overflow", math.MaxInt64 + 1, pipe, true, codes.InvalidArgument},
		{"missing pipe", 1, nil, false, codes.InvalidArgument},
		{"disabled", 1, pipe, false, codes.FailedPrecondition},
		{"disabled with output", 1, pipe, true, codes.FailedPrecondition},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := pb.Request_builder{Cmd: []*pb.Request_CmdType{{}, {}}, IdleLimit: tc.limit}.Build()
			if tc.pipe != nil {
				req.SetPipeMapping([]*pb.Request_PipeMap{tc.pipe})
			}
			if _, err := server.Exec(t.Context(), req); status.Code(err) != tc.want {
				t.Errorf("Exec: want %v, got %v", tc.want, err)
			}
			if tc.streamOut {
				req.GetCmd()[0].SetFiles([]*pb.Request_File{
					pb.Request_File_builder{StreamIn: &emptypb.Empty{}}.Build(),
					pb.Request_File_builder{StreamOut: &emptypb.Empty{}}.Build(),
				})
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			s := &idleExecStream{ctx: ctx, req: req}
			err := server.ExecStream(s)
			if status.Code(err) != tc.want || s.reads != 1 || s.sent {
				t.Fatalf("want %v before stream IO, got %v, reads=%d sent=%v", tc.want, err, s.reads, s.sent)
			}
		})
	}
}

func TestIdleResult(t *testing.T) {
	res, err := model.ConvertResponse(worker.Response{Results: []worker.Result{
		{Status: envexec.StatusIdlenessLimitExceeded, TerminationReason: "idleLimit"},
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(res.Results[0])
	if err != nil || !bytes.Contains(data, []byte(`"status":"Idleness Limit Exceeded"`)) ||
		!bytes.Contains(data, []byte(`"terminationReason":"idleLimit"`)) {
		t.Fatalf("unexpected response %s, %v", data, err)
	}
	rpc, err := convertPBResult(res.Results[0])
	if err != nil || rpc.GetStatus() != pb.Response_Result_IdlenessLimitExceeded || rpc.GetTerminationReason() != "idleLimit" {
		t.Fatalf("unexpected gRPC result %v, %v", rpc, err)
	}
}
