package grpcexecutor

import (
	"encoding/json"
	"testing"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/pb"
	"github.com/criyle/go-judge/worker"
	"google.golang.org/protobuf/proto"
)

func TestPipeTransferLimit(t *testing.T) {
	var req model.Request
	if err := json.Unmarshal([]byte(`{"pipeMapping":[{"max":3,"transferLimit":9}]}`), &req); err != nil {
		t.Fatal(err)
	}
	check := func(r *worker.Request, err error) {
		t.Helper()
		if err != nil || len(r.PipeMapping) != 1 || r.PipeMapping[0].TransferLimit != 9 || r.PipeMapping[0].Limit != 3 {
			t.Fatalf("incorrect pipe limits: %+v, %v", r, err)
		}
	}
	check(model.ConvertRequest(&req, nil))
	p := pb.Request_PipeMap_builder{Max: 3, TransferLimit: 9}.Build()
	rpc := pb.Request_builder{PipeMapping: []*pb.Request_PipeMap{p}}.Build()
	check(convertPBRequest(rpc, nil))
	check(model.ConvertRequest(convertPBStreamRequest(rpc), nil))
}

func TestPipeOverflowIndexZero(t *testing.T) {
	index := 0
	res, err := model.ConvertResponse(worker.Response{Results: []worker.Result{
		{Status: envexec.StatusOutputLimitExceeded, TerminationReason: "pipeOutputLimit", PipeIndex: &index},
		{Status: envexec.StatusAccepted},
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range res.Results {
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if i == 0 && (string(fields["pipeIndex"]) != "0" || string(fields["terminationReason"]) != `"pipeOutputLimit"`) {
			t.Fatalf("unexpected response %s", data)
		}
		if i == 1 && (fields["pipeIndex"] != nil || fields["terminationReason"] != nil) {
			t.Fatalf("unexpected response %s", data)
		}
		rpc, err := convertPBResult(r)
		if err != nil {
			t.Fatal(err)
		}
		data, err = proto.Marshal(rpc)
		if err != nil {
			t.Fatal(err)
		}
		var out pb.Response_Result
		if err := proto.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		if out.HasPipeIndex() != (i == 0) || out.GetPipeIndex() != 0 || out.GetTerminationReason() != r.TerminationReason {
			t.Fatalf("unexpected gRPC result %v", &out)
		}
	}
}
