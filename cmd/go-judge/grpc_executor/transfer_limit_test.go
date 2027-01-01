package grpcexecutor

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/pb"
	"github.com/criyle/go-judge/worker"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestPipeTransferLimit(t *testing.T) {
	var req model.Request
	if err := json.Unmarshal([]byte(`{"cmd":[{},{}],"pipeMapping":[{"out":{"index":1},"max":3,"transferLimit":9}]}`), &req); err != nil {
		t.Fatal(err)
	}
	check := func(r *worker.Request, err error) {
		t.Helper()
		if err != nil || len(r.PipeMapping) != 1 || r.PipeMapping[0].TransferLimit != 9 || r.PipeMapping[0].Limit != 3 {
			t.Fatalf("incorrect pipe limits: %+v, %v", r, err)
		}
	}
	check(model.ConvertRequest(&req, model.RequestConfig{}))
	p := pb.Request_PipeMap_builder{
		Out: pb.Request_PipeMap_PipeIndex_builder{Index: 1}.Build(),
		Max: 3, TransferLimit: 9,
	}.Build()
	rpc := pb.Request_builder{Cmd: []*pb.Request_CmdType{{}, {}}, PipeMapping: []*pb.Request_PipeMap{p}}.Build()
	check(convertPBRequest(rpc, model.RequestConfig{}))
	check(model.ConvertRequest(convertPBStreamRequest(rpc), model.RequestConfig{}))
}

func TestDisableZeroCopyWithoutTransferLimit(t *testing.T) {
	for _, disable := range []bool{false, true} {
		pipe := pb.Request_PipeMap_builder{
			Out:   pb.Request_PipeMap_PipeIndex_builder{Index: 1}.Build(),
			Proxy: true, DisableZeroCopy: disable,
		}.Build()
		req := pb.Request_builder{Cmd: []*pb.Request_CmdType{{}, {}}, PipeMapping: []*pb.Request_PipeMap{pipe}}.Build()
		got, err := convertPBRequest(req, model.RequestConfig{})
		if err != nil {
			t.Fatal(err)
		}
		if p := got.PipeMapping[0]; !p.Proxy || p.DisableZeroCopy != disable || p.TransferLimit != 0 {
			t.Fatalf("disableZeroCopy=%t: got %+v", disable, p)
		}
	}
}

type transferLimitStream struct {
	pb.Executor_ExecStreamServer
	req *pb.Request
}

func (s *transferLimitStream) Context() context.Context { return context.Background() }

func (s *transferLimitStream) Recv() (*pb.StreamRequest, error) {
	if s.req == nil {
		return nil, io.EOF
	}
	req := s.req
	s.req = nil
	return pb.StreamRequest_builder{ExecRequest: req}.Build(), nil
}

func TestInvalidTransferLimit(t *testing.T) {
	server := &execServer{}
	pipe := pb.Request_PipeMap_builder{TransferLimit: 1, In: pb.Request_PipeMap_PipeIndex_builder{Fd: 1}.Build()}.Build()
	req := pb.Request_builder{Cmd: []*pb.Request_CmdType{{}}, PipeMapping: []*pb.Request_PipeMap{pipe}}.Build()
	check := func() {
		t.Helper()
		if _, err := server.Exec(t.Context(), req); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("Exec returned %v, want InvalidArgument", err)
		}
		if err := server.ExecStream(&transferLimitStream{req: req}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("ExecStream returned %v, want InvalidArgument", err)
		}
	}
	check()
	req.SetCmd([]*pb.Request_CmdType{{}, {}})
	pipe.SetOut(pipe.GetIn())
	check()
	pipe.SetTransferLimit(0)
	check()
}

func TestStreamErrorWithoutTransferLimit(t *testing.T) {
	// A request conversion error unrelated to pipe limits keeps the original stream status.
	req := pb.Request_builder{Cmd: []*pb.Request_CmdType{{}}, PipeMapping: []*pb.Request_PipeMap{{}}}.Build()
	req.GetCmd()[0].SetFiles([]*pb.Request_File{{}})
	server := &execServer{}
	if err := server.ExecStream(&transferLimitStream{req: req}); status.Code(err) != codes.Internal {
		t.Fatalf("ExecStream returned %v, want Internal", err)
	}
}

func TestPipeTransferStatus(t *testing.T) {
	cancelled, err := envexec.StringToStatus("Group Cancelled")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		status envexec.Status
		name   string
		number int32
		order  int
	}{
		{envexec.StatusOutputLimitExceeded, "Output Limit Exceeded", 6, -1},
		{envexec.StatusOutputLimitExceeded, "Output Limit Exceeded", 6, -3},
		{envexec.StatusOutputLimitExceeded, "Output Limit Exceeded", 6, 2},
		{cancelled, "Group Cancelled", 14, 1},
		{envexec.StatusNonzeroExitStatus, "Nonzero Exit Status", 8, 1},
	} {
		res, err := model.ConvertResponse(worker.Response{Results: []worker.Result{{Status: tt.status, ExitOrder: tt.order}}}, false)
		if err != nil {
			t.Fatal(err)
		}
		r := res.Results[0]
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if fields["status"] != tt.name || fields["exitOrder"] != float64(tt.order) || fields["pipeIndex"] != nil || fields["terminationReason"] != nil {
			t.Fatalf("unexpected response %s", data)
		}
		rpc := convertPBResult(r)
		data, err = proto.Marshal(rpc)
		if err != nil {
			t.Fatal(err)
		}
		var got pb.Response_Result
		if err := proto.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if int32(got.GetStatus()) != tt.number || int(got.GetExitOrder()) != tt.order || (tt.status == cancelled && got.GetStatus().String() != "GroupCancelled") {
			t.Fatalf("unexpected gRPC result %v", &got)
		}
	}
}
