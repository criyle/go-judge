package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/criyle/go-judge/cmd/go-judge/config"
)

func TestIdleLimitNeedsNoCapabilityProbe(t *testing.T) {
	conf := &config.Config{}
	for path, handler := range map[string]http.HandlerFunc{
		"/version": generateHandleVersion(conf, nil),
		"/config":  generateHandleConfig(conf, nil),
	} {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		if _, ok := fields["idleLimit"]; ok {
			t.Errorf("%s still advertises an idleLimit capability", path)
		}
	}
}
