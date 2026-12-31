package restexecutor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/criyle/go-judge/worker"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap/zaptest"
)

func TestRunRejectsInvalidIdleLimit(t *testing.T) {
	router := gin.New()
	NewCmdHandle(worker.New(worker.Config{}), nil, zaptest.NewLogger(t)).Register(router)
	for _, body := range []string{
		`{"cmd":[{},{}],"pipeMapping":[{"in":{"fd":1},"out":{"index":1}}],"idleLimit":-1}`,
		`{"cmd":[{},{}],"pipeMapping":[{"in":{"fd":1},"out":{"index":1}}],"idleLimit":9223372036854775808}`,
		`{"cmd":[{}],"pipeMapping":[{"in":{"fd":1},"out":{"fd":0}}],"idleLimit":1}`,
		`{"cmd":[{},{}],"idleLimit":1}`,
		`{"cmd":[{},{}],"pipeMapping":[{"in":{"index":1,"fd":1},"out":{"index":1,"fd":1}}],"idleLimit":1}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/run", strings.NewReader(body))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s, status=%d, want 400", body, rec.Code)
		}
	}
}
