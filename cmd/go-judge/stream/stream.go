package stream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/worker"
	"go.uber.org/zap"
)

const (
	newBuffLen = 32 << 10
	minBuffLen = 4 << 10
)

// Stream defines the transport layer for the stream execution that
// stream input and output interactively
type Stream interface {
	Send(Response) error
	Recv() (*Request, error)
}

// Request defines operations receive from the remote
type Request struct {
	Request *model.Request
	Resize  *ResizeRequest
	Input   *InputRequest
	Cancel  *struct{}
}

// Response defines response to the remote
type Response struct {
	Response *model.Response
	Output   *OutputResponse
}

// ResizeRequest defines resize operation to the virtual terminal
type ResizeRequest struct {
	Index int `json:"index,omitempty"`
	Fd    int `json:"fd,omitempty"`
	Rows  int `json:"rows,omitempty"`
	Cols  int `json:"cols,omitempty"`
	X     int `json:"x,omitempty"`
	Y     int `json:"y,omitempty"`
}

// InputRequest defines input operation from the remote
type InputRequest struct {
	Index   int
	Fd      int
	Content []byte
}

// OutputResponse defines output result to the remote
type OutputResponse struct {
	Index   int
	Fd      int
	Content []byte
}

var (
	errInvalidRequest  = errors.New("invalid request")
	errFirstMustBeExec = errors.New("the first stream request must be exec request")
)

// Start runs one interactive command group. Workers with a custom interval
// must expose TimeLimitTickInterval() time.Duration for idleLimit preflight.
// The transport must unblock Recv when Start returns.
func Start(baseCtx context.Context, s Stream, w worker.Worker, srcPrefix []string, logger *zap.Logger) error {
	req, err := s.Recv()
	if err != nil {
		return err
	}
	if req.Request == nil {
		return errFirstMustBeExec
	}
	var tickInterval time.Duration
	if cfg, ok := w.(interface{ TimeLimitTickInterval() time.Duration }); ok && req.Request.IdleLimit != 0 {
		tickInterval = cfg.TimeLimitTickInterval()
	}
	done := make(chan struct{})
	rq, streamIn, streamOut, err := convertStreamRequest(req.Request, srcPrefix, tickInterval, done)
	if err != nil {
		return fmt.Errorf("convert exec request: %w", err)
	}
	if ce := logger.Check(zap.DebugLevel, "request"); ce != nil {
		ce.Write(zap.String("body", fmt.Sprintf("%+v", rq)))
	}

	// A cancel frame stops execution but still allows the final response.
	// A transport error stops both execution and delivery.
	ctx, cancel := context.WithCancelCause(baseCtx)
	execCtx, execCancel := context.WithCancel(ctx)
	defer execCancel()

	inputs := receive(ctx, s, cancel, execCancel)
	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		// Canceling a running process can interrupt a blocked pipe write.
		// Its final response still belongs to the client.
		if err := streamInput(execCtx, inputs, streamIn); err != nil && execCtx.Err() == nil {
			cancel(err)
		}
	}()

	var readers sync.WaitGroup
	outCh := make(chan *OutputResponse, len(streamOut))
	for _, so := range streamOut {
		readers.Go(func() { streamOutput(ctx, outCh, so) })
	}
	go func() { readers.Wait(); close(outCh) }()

	defer func() {
		cancel(nil)
		for _, f := range streamIn {
			f.Close()
		}
		for _, f := range streamOut {
			f.Close()
		}
		readers.Wait()
		<-inputDone
	}()

	rtCh := w.Execute(execCtx, rq)
	result, err := sendLoop(ctx, s, outCh, rtCh, done)
	if err != nil {
		cancel(err)
		if result == nil {
			// Transport failed before we consumed the worker's result.
			rt := <-rtCh
			result = &rt
		}
		result.Discard()
		return err
	}
	if ce := logger.Check(zap.DebugLevel, "response"); ce != nil {
		ce.Write(zap.String("body", fmt.Sprintf("%+v", *result)))
	}
	response, err := model.ConvertResponse(*result, false)
	if err != nil {
		return fmt.Errorf("convert response: %w", err)
	}
	if err := s.Send(Response{Response: &response}); err != nil {
		result.DiscardCached()
		return err
	}
	return nil
}

// Read one frame ahead so a cancel or disconnect can interrupt a
// blocked stdin write. Recv itself may block until the RPC handler returns.
func receive(ctx context.Context, s Stream, cancel context.CancelCauseFunc, execCancel context.CancelFunc) <-chan *Request {
	inputs := make(chan *Request)
	go func() {
		defer close(inputs)
		for ctx.Err() == nil {
			in, err := s.Recv()
			if err == io.EOF {
				return
			}
			if err != nil {
				cancel(err)
				return
			}
			if in.Cancel != nil {
				execCancel()
				return
			}
			select {
			case inputs <- in:
			case <-ctx.Done():
				return
			}
		}
	}()
	return inputs
}

// Drain all output before returning the final result, even if it arrived first.
func sendLoop(ctx context.Context, s Stream, outCh <-chan *OutputResponse, rtCh <-chan worker.Response, done chan<- struct{}) (*worker.Response, error) {
	var result *worker.Response
	for result == nil || outCh != nil {
		select {
		case <-ctx.Done():
			return result, context.Cause(ctx)
		case o, ok := <-outCh:
			if !ok {
				outCh = nil
				continue
			}
			if err := s.Send(Response{Output: o}); err != nil {
				return result, fmt.Errorf("send output: %w", err)
			}
		case rt := <-rtCh:
			result = &rt
			rtCh = nil
			close(done)
		}
	}
	return result, nil
}

func convertStreamRequest(m *model.Request, srcPrefix []string, tickInterval time.Duration, done <-chan struct{}) (req *worker.Request, streamIn []*fileStreamIn, streamOut []*fileStreamOut, err error) {
	type cmdStream struct {
		index int
		fd    int
		f     worker.CmdFile
	}
	defer func() {
		if err != nil {
			for _, fi := range streamIn {
				fi.Close()
			}
			streamIn = nil
			for _, fi := range streamOut {
				fi.Close()
			}
			streamOut = nil
		}
	}()
	var streams []cmdStream
	for i, c := range m.Cmd {
		for j, f := range c.Files {
			switch {
			case f == nil:
				continue
			case f.StreamIn:
				si := newFileStreamIn(i, j, c.TTY)
				streamIn = append(streamIn, si)
				streams = append(streams, cmdStream{index: i, fd: j, f: si})
				c.Files[j] = nil
			case f.StreamOut:
				so := newFileStreamOut(i, j, done)
				streamOut = append(streamOut, so)
				streams = append(streams, cmdStream{index: i, fd: j, f: so})
				c.Files[j] = nil
			}
		}
	}
	req, err = model.ConvertRequest(m, srcPrefix)
	if err != nil {
		return
	}
	if err = req.ValidateIdleLimit(tickInterval); err != nil {
		return
	}
	for _, f := range streams {
		req.Cmd[f.index].Files[f.fd] = f.f
	}
	return
}

func streamInput(ctx context.Context, inputs <-chan *Request, si []*fileStreamIn) error {
	inf := make(map[[2]int]*fileStreamIn, len(si))
	for _, f := range si {
		inf[[2]int{f.index, f.fd}] = f
	}
	for {
		var in *Request
		select {
		case <-ctx.Done():
			return nil
		case frame, ok := <-inputs:
			if !ok {
				// A gRPC client may half-close stdin while still reading stdout.
				for _, f := range si {
					f.Close()
				}
				return nil
			}
			in = frame
		}
		switch {
		case in.Input != nil:
			f, ok := inf[[2]int{in.Input.Index, in.Input.Fd}]
			if !ok {
				return fmt.Errorf("input does not exist: %d/%d", in.Input.Index, in.Input.Fd)
			}
			_, err := f.Write(in.Input.Content)
			if err == io.EOF { // file closed with io.EOF
				return nil
			}
			if err != nil {
				return fmt.Errorf("write to input %d/%d: %w", in.Input.Index, in.Input.Fd, err)
			}

		case in.Resize != nil:
			f, ok := inf[[2]int{in.Resize.Index, in.Resize.Fd}]
			if !ok {
				return fmt.Errorf("input does not exist: %d/%d", in.Resize.Index, in.Resize.Fd)
			}
			if err := f.SetSize(&envexec.TerminalSize{
				Cols: uint16(in.Resize.Cols),
				Rows: uint16(in.Resize.Rows),
				X:    uint16(in.Resize.X),
				Y:    uint16(in.Resize.Y),
			}); err != nil {
				return fmt.Errorf("resize %d/%d: %w", in.Resize.Index, in.Resize.Fd, err)
			}

		default:
			return errInvalidRequest
		}
	}
}

func streamOutput(ctx context.Context, outCh chan *OutputResponse, so *fileStreamOut) {
	var buf []byte
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if len(buf) < minBuffLen {
			buf = make([]byte, newBuffLen)
		}

		n, err := so.Read(buf)
		if err != nil { // file closed with io.EOF
			return
		}
		select {
		case <-ctx.Done():
			return
		case outCh <- &OutputResponse{
			Index:   so.index,
			Fd:      so.fd,
			Content: buf[:n],
		}:
		}
		buf = buf[n:]
	}
}
