//go:build integration

package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestStreamWebSocket(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		cancel       bool
	}{
		{"echo", "read line; echo \"$line\"", false},
		{"cancel", "read line; echo \"$line\"; exec /bin/sleep 30", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, _, err := websocket.DefaultDialer.Dial("ws://localhost:5050/stream", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetReadDeadline(time.Now().Add(8 * time.Second))
			send := func(data []byte) {
				t.Helper()
				if err := conn.WriteMessage(websocket.BinaryMessage, data); err != nil {
					t.Fatal(err)
				}
			}
			req := Request{Cmd: []Cmd{{
				Args:     []string{"/bin/sh", "-c", tc.script},
				Files:    []*CmdFile{{StreamIn: true}, {StreamOut: true}, {StreamOut: true}},
				CPULimit: 30e9, MemoryLimit: 128 << 20, ProcLimit: 8,
			}}}
			b, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			send(append([]byte{1}, b...))
			send(append([]byte{3, 0}, []byte("hello\n")...))
			var output strings.Builder
			for {
				_, data, err := conn.ReadMessage()
				if err != nil || len(data) < 2 {
					t.Fatalf("read frame %q: %v", data, err)
				}
				switch data[0] {
				case 2:
					if data[1] != 1 {
						t.Fatalf("unexpected output fd: %q", data)
					}
					output.Write(data[2:])
					if tc.cancel && output.String() == "hello\n" {
						// Fill stdin while sleep is not reading. Cancellation must still reach the worker.
						send(append([]byte{3, 0}, make([]byte, 1<<20)...))
						send([]byte{4})
					}
				case 1:
					var response struct {
						Results []Result `json:"results"`
					}
					if err := json.Unmarshal(data[1:], &response); err != nil || len(response.Results) != 1 {
						t.Fatalf("result %q: %v", data, err)
					}
					if output.String() != "hello\n" {
						t.Fatalf("missing output before final frame: %q", output.String())
					}
					status := response.Results[0].Status
					if (!tc.cancel && status != "Accepted") || (tc.cancel && status != "Signalled" && status != "Time Limit Exceeded") {
						t.Fatalf("unexpected result: %s", data[1:])
					}
					return
				default:
					t.Fatalf("unexpected frame %d", data[0])
				}
			}
		})
	}
}
