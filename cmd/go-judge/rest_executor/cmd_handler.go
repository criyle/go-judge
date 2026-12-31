package restexecutor

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/worker"
	"go.uber.org/zap"
)

type cmdHandle struct {
	worker    worker.Worker
	srcPrefix []string
	logger    *zap.Logger
}

// NewCmdHandle creates a new command handle
func NewCmdHandle(worker worker.Worker, srcPrefix []string, logger *zap.Logger) Register {
	return &cmdHandle{
		worker:    worker,
		srcPrefix: srcPrefix,
		logger:    logger,
	}
}

func (c *cmdHandle) Register(r *http.ServeMux) {
	// Run handle
	r.HandleFunc("POST /run", c.handleRun)
}

func (c *cmdHandle) handleRun(w http.ResponseWriter, request *http.Request) {
	var req model.Request
	if err := json.NewDecoder(request.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, err.Error())
		return
	}

	if len(req.Cmd) == 0 {
		writeJSON(w, http.StatusBadRequest, "no cmd provided")
		return
	}
	r, err := model.ConvertRequest(&req, c.srcPrefix)
	if err != nil {
		statusCode := http.StatusBadRequest
		if errors.Is(err, worker.ErrFileNotFound) {
			statusCode = http.StatusNotFound
		}
		writeJSON(w, statusCode, err.Error())
		return
	}
	if ce := c.logger.Check(zap.DebugLevel, "request"); ce != nil {
		ce.Write(zap.String("body", fmt.Sprintf("%+v", r)))
	}
	rt := c.worker.Submit(request.Context(), r)
	if request.Context().Err() != nil {
		rt.Discard()
		return
	}
	if ce := c.logger.Check(zap.DebugLevel, "response"); ce != nil {
		ce.Write(zap.String("body", fmt.Sprintf("%+v", rt)))
	}
	if rt.Error != nil {
		rt.Discard()
		statusCode := http.StatusInternalServerError
		if errors.Is(rt.Error, worker.ErrFileNotFound) {
			statusCode = http.StatusNotFound
		} else if errors.Is(rt.Error, worker.ErrInvalidIdleLimit) {
			statusCode = http.StatusBadRequest
		}
		writeJSON(w, statusCode, rt.Error.Error())
		return
	}

	res, err := model.ConvertResponse(rt, true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer res.Close()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")

	if err := json.NewEncoder(w).Encode(res.Results); err != nil {
		rt.DiscardCached()
		c.logger.Error("encode response", zap.Error(err))
		return
	}
	// Flush cached IDs while write errors can still be handled.
	for _, result := range res.Results {
		if len(result.FileIDs) == 0 {
			continue
		}
		err := http.NewResponseController(w).Flush()
		if request.Context().Err() != nil || (err != nil && !errors.Is(err, http.ErrNotSupported)) {
			rt.DiscardCached()
		}
		return
	}
}
