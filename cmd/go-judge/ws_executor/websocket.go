package wsexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/cmd/go-judge/stream"
	"github.com/criyle/go-judge/worker"
	"github.com/gorilla/websocket"
	"go.uber.org/zap"
)

var _ Register = &wsHandle{}

// Register registers web socket handle /ws
type Register interface {
	Register(*http.ServeMux)
}

// New creates new websocket handle
func New(worker worker.Worker, srcPrefix []string, logger *zap.Logger) Register {
	return &wsHandle{
		worker:    worker,
		srcPrefix: srcPrefix,
		logger:    logger,
	}
}

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

const (
	maxPendingRequests = 128
	writeWait          = 10 * time.Second
	pongWait           = 60 * time.Second
	pingPeriod         = 50 * time.Second
)

type wsHandle struct {
	worker    worker.Worker
	srcPrefix []string
	logger    *zap.Logger
}

type wsRequest struct {
	model.Request
	CancelRequestID string `json:"cancelRequestId"`
	decodeErr       error
}

func (h *wsHandle) Register(r *http.ServeMux) {
	r.HandleFunc("GET /ws", h.handleWS)
	r.HandleFunc("GET /stream", h.handleStream)
}

// The handler owns the connection. Gorilla permits control frames concurrently
// with the single data writer. Closing the socket interrupts blocked I/O.
func (h *wsHandle) serve(w http.ResponseWriter, req *http.Request, run func(context.Context, *websocket.Conn) error) {
	conn, err := upgrader.Upgrade(w, req, nil)
	if err != nil {
		h.logger.Debug("websocket upgrade", zap.Error(err))
		return
	}
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(pongWait)) })
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err := run(ctx, conn); err != nil && !isExpectedWSClose(err) {
		h.logger.Debug("websocket", zap.Error(err))
	}
}

func (h *wsHandle) handleWS(w http.ResponseWriter, req *http.Request) {
	h.serve(w, req, h.runWS)
}

func ping(conn *websocket.Conn) error {
	return conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeWait))
}

func readRequests(ctx context.Context, conn *websocket.Conn, requests chan<- wsRequest, cancel context.CancelCauseFunc) {
	for {
		var req wsRequest
		if err := conn.ReadJSON(&req); err != nil {
			var typeErr *json.UnmarshalTypeError
			if !errors.As(err, &typeErr) || (typeErr.Field != "Request.idleLimit" && typeErr.Field != "idleLimit") {
				cancel(err)
				conn.Close()
				return
			}
			// A field type error leaves the frame consumed and requestId decoded.
			req.decodeErr = worker.ErrInvalidIdleLimit
		}
		select {
		case <-ctx.Done():
			return
		case requests <- req:
		}
	}
}

// Only this loop writes responses and owns the pending request IDs.
func (h *wsHandle) runWS(base context.Context, conn *websocket.Conn) error {
	ctx, cancel := context.WithCancelCause(base)
	defer cancel(nil)
	pending := make(pendingRequests)
	requests := make(chan wsRequest)
	results := make(chan worker.Response)
	go readRequests(ctx, conn, requests, cancel)
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ticker.C:
			if err := ping(conn); err != nil {
				return err
			}
		case req := <-requests:
			if req.decodeErr != nil {
				if err := writeResult(conn, worker.Response{RequestID: req.RequestID, Error: req.decodeErr}); err != nil {
					return err
				}
				continue
			}
			if req.CancelRequestID != "" {
				pending.Cancel(req.CancelRequestID)
				continue
			}
			r, err := model.ConvertRequest(&req.Request, h.srcPrefix)
			if errors.Is(err, model.ErrInvalidPipeMapping) {
				if err := writeResult(conn, worker.Response{RequestID: req.RequestID, Error: err}); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			job, stop := context.WithCancel(ctx)
			if err := pending.Add(r.RequestID, stop); err != nil {
				stop()
				if err := writeResult(conn, worker.Response{RequestID: r.RequestID, Error: err}); err != nil {
					return err
				}
				continue
			}
			go func() {
				result := h.worker.Submit(job, r)
				select {
				case <-ctx.Done():
					result.Discard()
				case results <- result:
				}
			}()
		case result := <-results:
			pending.Remove(result.RequestID)
			if err := writeResult(conn, result); err != nil {
				return err
			}
		}
	}
}

func writeResult(conn *websocket.Conn, result worker.Response) error {
	resp, err := model.ConvertResponse(result, false)
	conn.SetWriteDeadline(time.Now().Add(writeWait))
	if err != nil {
		return conn.WriteJSON(model.Response{RequestID: result.RequestID, ErrorMsg: err.Error()})
	}
	if err := conn.WriteJSON(resp); err != nil {
		result.DiscardCached()
		return err
	}
	return nil
}

func (h *wsHandle) handleStream(w http.ResponseWriter, req *http.Request) {
	h.serve(w, req, func(ctx context.Context, conn *websocket.Conn) error {
		// The interactive send loop may block waiting for process output.
		go func() {
			ticker := time.NewTicker(pingPeriod)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if ping(conn) != nil {
						conn.Close()
						return
					}
				}
			}
		}()
		s := &streamWrapper{conn: conn}
		err := stream.Start(ctx, s, h.worker, h.srcPrefix, h.logger)
		if errors.Is(err, worker.ErrInvalidIdleLimit) || errors.Is(err, model.ErrInvalidPipeMapping) {
			return s.Send(stream.Response{Response: &model.Response{ErrorMsg: err.Error()}})
		}
		return err
	})
}

func isExpectedWSClose(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	if websocket.IsCloseError(err,
		websocket.CloseNormalClosure,
		websocket.CloseGoingAway,
		websocket.CloseNoStatusReceived,
	) {
		return true
	}
	return false
}

type pendingRequests map[string]context.CancelFunc

func (c pendingRequests) Add(reqID string, cancel context.CancelFunc) error {
	if reqID == "" {
		return errors.New("empty request id")
	}
	if _, exists := c[reqID]; exists {
		return fmt.Errorf("duplicated request id: %q", reqID)
	}
	if len(c) >= maxPendingRequests {
		return errors.New("too many outstanding websocket requests")
	}
	c[reqID] = cancel
	return nil
}

// Reserve canceled IDs until the original job returns its result.
func (c pendingRequests) Cancel(reqID string) {
	if cancel := c[reqID]; cancel != nil {
		cancel()
	}
}

func (c pendingRequests) Remove(reqID string) {
	c.Cancel(reqID)
	delete(c, reqID)
}
