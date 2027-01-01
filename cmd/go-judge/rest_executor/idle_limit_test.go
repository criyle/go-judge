package restexecutor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"go.uber.org/zap/zaptest"
)

func TestRunRejectsInvalidIdleLimit(t *testing.T) {
	router := http.NewServeMux()
	NewCmdHandle(&mockWorker{}, model.RequestConfig{}, zaptest.NewLogger(t)).Register(router)
	for _, body := range []string{
		`{"cmd":[{},{}],"pipeMapping":[{"out":{"index":1}}],"idleLimit":99999999}`,
		`{"cmd":[{},{}],"pipeMapping":[{"in":{"fd":1},"out":{"index":1}}],"idleLimit":-1}`,
		`{"cmd":[{},{}],"pipeMapping":[{"in":{"fd":1},"out":{"index":1}}],"idleLimit":9223372036854775808}`,
		`{"cmd":[{}],"pipeMapping":[{"in":{"fd":1},"out":{"fd":0}}],"idleLimit":100000000}`,
		`{"cmd":[{},{}],"idleLimit":100000000}`,
		`{"cmd":[{},{}],"pipeMapping":[{"in":{"index":1,"fd":1},"out":{"index":1,"fd":1}}],"idleLimit":100000000}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/run", strings.NewReader(body))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s, status=%d, want 400", body, rec.Code)
		}
	}
}
