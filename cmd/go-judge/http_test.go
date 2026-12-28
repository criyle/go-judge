package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/config"
	"github.com/criyle/go-judge/filestore"
	"github.com/gorilla/websocket"
	"go.uber.org/zap"
)

func TestHTTPContract(t *testing.T) {
	old := logger
	logger = zap.NewNop()
	t.Cleanup(func() { logger = old })
	conf := &config.Config{Release: true, AuthToken: "test-token"}
	store := filestore.NewFileLocalStore(t.TempDir())
	defer store.Close()
	h := initHTTPMux(conf, nil, store, nil)
	for _, tc := range []struct {
		method, path string
		token        bool
		status       int
		body         string
	}{
		{"GET", "/version", false, 200, ""},
		{"GET", "/config", false, 200, ""},
		{"GET", "/file", false, 401, ""},
		{"POST", "/file", false, 401, ""},
		{"GET", "/file/id", false, 401, ""},
		{"DELETE", "/file/id", false, 401, ""},
		{"POST", "/run", false, 401, ""},
		{"GET", "/ws", false, 401, ""},
		{"GET", "/stream", false, 401, ""},
		{"POST", "/run", true, 400, `"no cmd provided"`},
		{"GET", "/file", true, 200, "{}"},
		{"GET", "/file/id", true, 404, ""},
		{"DELETE", "/file/id", true, 404, ""},
		{"POST", "/file", true, 400, ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}"))
		if tc.token {
			req.Header.Set("Authorization", "Bearer test-token")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("%s %s: got %d, want %d", tc.method, tc.path, w.Code, tc.status)
		}
		if tc.status == 200 && tc.path != "/file" {
			var v map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v["stream"] != true || v["copyOutOptional"] != true {
				t.Errorf("%s: %s", tc.path, w.Body)
			}
		} else if strings.TrimSpace(w.Body.String()) != tc.body {
			t.Errorf("%s: got %q, want %q", tc.path, w.Body, tc.body)
		}
	}
}

func TestHTTPUpgrade(t *testing.T) {
	old := logger
	logger = zap.NewNop()
	t.Cleanup(func() { logger = old })
	h := initHTTPMux(&config.Config{Release: true}, nil, nil, nil)
	srv := httptest.NewServer(h)
	defer srv.Close()
	for _, path := range []string{"/ws", "/stream"} {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+path, nil)
		if err != nil {
			t.Fatal(path, err)
		}
		conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
		conn.Close()
	}
}

func TestHTTPRecovery(t *testing.T) {
	h := httpMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/partial" {
			w.Write([]byte("partial"))
		}
		panic("test")
	}), zap.NewNop(), false)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 500 || w.Body.Len() != 0 {
		t.Fatalf("unexpected panic response: %v", w)
	}
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Errorf("expected connection abort after partial write, got %v", v)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/partial", nil))
}
