package wsexecutor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/worker"
	"github.com/gorilla/websocket"
	"go.uber.org/zap"
)

type blockingWorker struct {
	worker.Worker
	started chan string
	stopped chan string
}

func (w *blockingWorker) Execute(ctx context.Context, r *worker.Request) <-chan worker.Response {
	ch := make(chan worker.Response, 1)
	w.started <- r.RequestID
	go func() {
		<-ctx.Done()
		w.stopped <- r.RequestID
		ch <- worker.Response{RequestID: r.RequestID}
	}()
	return ch
}

func (w *blockingWorker) Submit(ctx context.Context, r *worker.Request) worker.Response {
	return <-w.Execute(ctx, r)
}

func waitID(t *testing.T, ch <-chan string, id string) {
	t.Helper()
	select {
	case got := <-ch:
		if got != id {
			t.Fatalf("got %q, want %q", got, id)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %q", id)
	}
}

func TestWebSocketCancellation(t *testing.T) {
	for _, path := range []string{"/ws", "/stream"} {
		for _, disconnect := range []bool{false, true} {
			name := "cancel"
			if disconnect {
				name = "disconnect"
			}
			t.Run(path+"/"+name, func(t *testing.T) {
				w := &blockingWorker{started: make(chan string, 2), stopped: make(chan string, 2)}
				mux := http.NewServeMux()
				New(w, nil, zap.NewNop()).Register(mux)
				returned := make(chan struct{})
				srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					defer close(returned)
					mux.ServeHTTP(rw, r)
				}))
				defer srv.Close()
				c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				c.SetReadDeadline(time.Now().Add(3 * time.Second))
				const req = `{"requestId":"one","cmd":[{"args":["/bin/true"]}]}`
				kind, data, cancel := websocket.TextMessage, []byte(req), []byte(`{"cancelRequestId":"one"}`)
				if path == "/stream" {
					kind = websocket.BinaryMessage
					data = append([]byte{1}, data...)
					cancel = []byte{4}
				}
				if err := c.WriteMessage(kind, data); err != nil {
					t.Fatal(err)
				}
				waitID(t, w.started, "one")
				if path == "/ws" && !disconnect {
					// An invalid second request must not cancel the first one.
					bad := model.Request{RequestID: "two", Cmd: []model.Cmd{{}, {}}, PipeMapping: []model.PipeMap{{}}}
					if err := c.WriteJSON(bad); err != nil {
						t.Fatal(err)
					}
					var reply model.Response
					if err := c.ReadJSON(&reply); err != nil || reply.RequestID != "two" || !strings.Contains(reply.ErrorMsg, "invalid pipe mapping") {
						t.Fatalf("invalid mapping reply: %+v %v", reply, err)
					}
					for _, limit := range []string{"-1", "0.5", "18446744073709551616", `"bad"`} {
						data := []byte(`{"idleLimit":` + limit + `,"requestId":"three"}`)
						if err := c.WriteMessage(kind, data); err != nil {
							t.Fatal(err)
						}
						var got model.Response
						if err := c.ReadJSON(&got); err != nil || got.RequestID != "three" || !strings.Contains(got.ErrorMsg, "invalid idleLimit") {
							t.Fatalf("idleLimit %s reply: %+v %v", limit, got, err)
						}
					}
					select {
					case id := <-w.stopped:
						t.Fatalf("unrelated request %q canceled", id)
					default:
					}
				}
				if disconnect {
					c.Close()
				} else {
					if err := c.WriteMessage(kind, cancel); err != nil {
						t.Fatal(err)
					}
				}
				waitID(t, w.stopped, "one")
				if !disconnect {
					if path == "/stream" {
						_, b, err := c.ReadMessage()
						if err != nil || len(b) < 2 || b[0] != 1 {
							t.Fatalf("final frame: %q %v", b, err)
						}
					} else {
						var result model.Response
						if err := c.ReadJSON(&result); err != nil || result.RequestID != "one" {
							t.Fatalf("final response: %v %v", result, err)
						}
						// The same ID is available once the response has been delivered.
						if err := c.WriteMessage(kind, data); err != nil {
							t.Fatal(err)
						}
						waitID(t, w.started, "one")
						c.Close()
						waitID(t, w.stopped, "one")
					}
				}
				select {
				case <-returned:
				case <-time.After(3 * time.Second):
					t.Fatal("connection handler did not return")
				}
			})
		}
	}
}

func TestCancelReservesRequestID(t *testing.T) {
	m := make(pendingRequests)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := m.Add("req", cancel); err != nil {
		t.Fatal(err)
	}
	m.Cancel("req")
	if ctx.Err() == nil {
		t.Fatal("request still active")
	}
	if m.Add("req", func() {}) == nil {
		t.Fatal("reused an active request ID")
	}
	m.Remove("req")
	if err := m.Add("req", func() {}); err != nil {
		t.Fatal(err)
	}
}

func TestWebSocketOverloadStillAcceptsCancel(t *testing.T) {
	w := &blockingWorker{started: make(chan string, maxPendingRequests+1), stopped: make(chan string, maxPendingRequests+1)}
	mux := http.NewServeMux()
	New(w, nil, zap.NewNop()).Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for i := 0; i <= maxPendingRequests; i++ {
		if err := c.WriteJSON(model.Request{RequestID: strconv.Itoa(i), Cmd: []model.Cmd{{Args: []string{"/bin/true"}}}}); err != nil {
			t.Fatal(err)
		}
	}
	var reply model.Response
	if err := c.ReadJSON(&reply); err != nil || reply.RequestID != strconv.Itoa(maxPendingRequests) || reply.ErrorMsg == "" {
		t.Fatalf("overload reply: %+v %v", reply, err)
	}
	if err := c.WriteJSON(wsRequest{CancelRequestID: "0"}); err != nil {
		t.Fatal(err)
	}
	waitID(t, w.stopped, "0")
	c.Close()
	for i := 1; i < maxPendingRequests; i++ {
		select {
		case <-w.stopped:
		case <-time.After(3 * time.Second):
			t.Fatalf("only %d jobs stopped after disconnect", i)
		}
	}
}
