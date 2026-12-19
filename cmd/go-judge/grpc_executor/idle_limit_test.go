package grpcexecutor

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/pb"
	"github.com/criyle/go-judge/worker"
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
