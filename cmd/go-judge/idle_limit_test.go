package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/criyle/go-judge/cmd/go-judge/config"
	"github.com/gin-gonic/gin"
)

func TestIdleLimitCapability(t *testing.T) {
	for _, tc := range []struct {
		kind        int
		controllers []string
		supported   bool
	}{
		{0, []string{"cpuacct"}, false},
		{1, []string{"cpu"}, false},
		{1, []string{"cpu", "cpuacct"}, true},
		{2, nil, true},
	} {
		param := map[string]any{"cgroupType": tc.kind, "cgroupControllers": tc.controllers}
		conf := &config.Config{}
		router := gin.New()
		router.GET("/version", generateHandleVersion(conf, param))
		router.GET("/config", generateHandleConfig(conf, param))
		for _, path := range []string{"/version", "/config"} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			var response struct {
				IdleLimit *bool `json:"idleLimit"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.IdleLimit == nil || *response.IdleLimit != (runtime.GOOS == "linux" && tc.supported) {
				t.Errorf("%s, %v: unexpected capability %s", path, param, rec.Body)
			}
		}
	}
}
