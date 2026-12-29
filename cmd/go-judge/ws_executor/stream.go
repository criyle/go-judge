package wsexecutor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/cmd/go-judge/stream"
	"github.com/gorilla/websocket"
)

var _ stream.Stream = &streamWrapper{}

const maxPackedStreamField = 15

var errStreamFieldTooLarge = errors.New("stream index or fd exceeds websocket wire limit")

type streamWrapper struct {
	conn *websocket.Conn
}

// Send returns only once the frame is written, so backpressure and write
// errors reach the execution loop even after the last input frame.
func (w *streamWrapper) Send(r stream.Response) error {
	w.conn.SetWriteDeadline(time.Now().Add(writeWait))
	writer, err := w.conn.NextWriter(websocket.BinaryMessage)
	if err != nil {
		return err
	}
	switch {
	case r.Response != nil:
		if _, err = writer.Write([]byte{1}); err != nil {
			return err
		}
		if err = json.NewEncoder(writer).Encode(r.Response); err != nil {
			return err
		}
	case r.Output != nil:
		if r.Output.Index > maxPackedStreamField || r.Output.Fd > maxPackedStreamField {
			return errStreamFieldTooLarge
		}
		if _, err = writer.Write([]byte{2, byte(r.Output.Index<<4 | r.Output.Fd)}); err != nil {
			return err
		}
		if _, err = writer.Write(r.Output.Content); err != nil {
			return err
		}
	}
	return writer.Close()
}

func (w *streamWrapper) Recv() (*stream.Request, error) {
	conn := w.conn
	_, buf, err := conn.ReadMessage()
	if err != nil {
		return nil, err
	}
	if len(buf) == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	var req stream.Request
	switch buf[0] {
	case 1:
		req.Request = new(model.Request)
		if err := json.Unmarshal(buf[1:], req.Request); err != nil {
			return nil, err
		}
		if err := validateStreamRequestLimits(req.Request); err != nil {
			return nil, err
		}
	case 2:
		req.Resize = new(stream.ResizeRequest)
		if err := json.Unmarshal(buf[1:], req.Resize); err != nil {
			return nil, err
		}
	case 3:
		if len(buf) < 2 {
			return nil, io.ErrUnexpectedEOF
		}
		req.Input = new(stream.InputRequest)
		req.Input.Index = int(buf[1]>>4) & 0xf
		req.Input.Fd = int(buf[1]) & 0xf
		req.Input.Content = buf[2:]
	case 4:
		req.Cancel = new(struct{})
	default:
		return nil, fmt.Errorf("invalid type code: %d", buf[0])
	}
	return &req, nil
}

func validateStreamRequestLimits(req *model.Request) error {
	for i, c := range req.Cmd {
		if i > maxPackedStreamField {
			for _, f := range c.Files {
				if f != nil && (f.StreamIn || f.StreamOut) {
					return fmt.Errorf("%w: cmd index %d", errStreamFieldTooLarge, i)
				}
			}
		}
		for j, f := range c.Files {
			if f == nil || (!f.StreamIn && !f.StreamOut) {
				continue
			}
			if j > maxPackedStreamField {
				return fmt.Errorf("%w: fd %d", errStreamFieldTooLarge, j)
			}
		}
	}
	return nil
}
