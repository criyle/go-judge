package wsexecutor

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/worker"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"go.uber.org/zap"
)

func TestStreamRejectsIdleLimit(t *testing.T) {
	router := gin.New()
	done := make(chan any, 1)
	router.Use(func(c *gin.Context) {
		defer func() { done <- recover() }()
		c.Next()
	})
	New(worker.New(worker.Config{DisableIdleLimit: true}), nil, zap.NewNop()).Register(router)
	server := httptest.NewServer(router)
	defer server.Close()

	for _, body := range []string{
		`{"idleLimit":1,"cmd":[{},{}]}`,
		`{"idleLimit":1,"cmd":[{},{"files":[null,{"streamOut":true}]}],"pipeMapping":[{"in":{"fd":1},"out":{"index":1}}]}`,
	} {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.WriteMessage(websocket.BinaryMessage, append([]byte{1}, body...)); err != nil {
			t.Fatal(err)
		}
		conn.SetReadDeadline(time.Now().Add(time.Second))
		_, frame, err := conn.ReadMessage()
		if err != nil || len(frame) < 2 || frame[0] != 1 {
			t.Fatalf("expected error response for %s, got %q, %v", body, frame, err)
		}
		select {
		case panicValue := <-done:
			if panicValue != nil {
				t.Fatalf("stream handler panicked: %v", panicValue)
			}
		case <-time.After(time.Second):
			t.Fatal("stream handler did not return")
		}
		var resp model.Response
		if err := json.Unmarshal(frame[1:], &resp); err != nil || !strings.Contains(resp.ErrorMsg, "idleLimit") {
			t.Errorf("expected idleLimit error, got %q, %v", frame, err)
		}
	}
}

func TestValidateStreamRequestLimitsRejectsLargeCommandIndex(t *testing.T) {
	req := &model.Request{
		Cmd: make([]model.Cmd, maxPackedStreamField+2),
	}
	req.Cmd[maxPackedStreamField+1].Files = []*model.CmdFile{{StreamOut: true}}

	err := validateStreamRequestLimits(req)
	if !errors.Is(err, errStreamFieldTooLarge) {
		t.Fatalf("expected stream field limit error, got %v", err)
	}
}

func TestValidateStreamRequestLimitsRejectsLargeFD(t *testing.T) {
	req := &model.Request{
		Cmd: []model.Cmd{{
			Files: make([]*model.CmdFile, maxPackedStreamField+2),
		}},
	}
	req.Cmd[0].Files[maxPackedStreamField+1] = &model.CmdFile{StreamIn: true}

	err := validateStreamRequestLimits(req)
	if !errors.Is(err, errStreamFieldTooLarge) {
		t.Fatalf("expected stream field limit error, got %v", err)
	}
}

func TestValidateStreamRequestLimitsAllowsBoundaryValues(t *testing.T) {
	req := &model.Request{
		Cmd: make([]model.Cmd, maxPackedStreamField+1),
	}
	req.Cmd[maxPackedStreamField].Files = make([]*model.CmdFile, maxPackedStreamField+1)
	req.Cmd[maxPackedStreamField].Files[maxPackedStreamField] = &model.CmdFile{StreamOut: true}

	if err := validateStreamRequestLimits(req); err != nil {
		t.Fatalf("expected boundary values to pass, got %v", err)
	}
}
