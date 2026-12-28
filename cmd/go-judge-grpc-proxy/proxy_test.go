package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/criyle/go-judge/pb"
	"google.golang.org/grpc"
)

type uploadClient struct {
	pb.ExecutorClient
	stream uploadStream
}

func (c *uploadClient) FileAddStream(ctx context.Context, _ ...grpc.CallOption) (pb.Executor_FileAddStreamClient, error) {
	c.stream.ctx = ctx
	return &c.stream, nil
}

type uploadStream struct {
	pb.Executor_FileAddStreamClient
	ctx       context.Context
	chunks    []*pb.FileContent
	committed bool
}

func (s *uploadStream) Send(chunk *pb.FileContent) error {
	s.chunks = append(s.chunks, chunk)
	return nil
}

func (s *uploadStream) CloseAndRecv() (*pb.FileID, error) {
	s.committed = true
	return pb.FileID_builder{FileID: "test"}.Build(), nil
}

func TestFilePost(t *testing.T) {
	const header = "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.bin\"\r\n\r\n"
	const end = "\r\n--b--\r\n"
	large := strings.Repeat("a", 256<<10) + "tail"
	for _, tc := range []struct {
		name, data, suffix string
		status             int
	}{
		{"empty", "", end, 200},
		{"multiple chunks", large, end, 200},
		{"invalid trailing part", large, "\r\n--b\r\nbroken", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := new(uploadClient)
			p := execProxy{client: client}
			r := httptest.NewRequest("POST", "/file", strings.NewReader(header+tc.data+tc.suffix))
			r.Header.Set("Content-Type", "multipart/form-data; boundary=b")
			w := httptest.NewRecorder()
			p.FilePost(w, r)
			s := &client.stream
			if w.Code != tc.status || s.committed != (tc.status == 200) {
				t.Fatalf("status %d, committed %t", w.Code, s.committed)
			}
			if len(s.chunks) == 0 || s.chunks[0].GetName() != "a.bin" || (tc.data != "" && len(s.chunks) < 2) {
				t.Fatalf("unexpected upload with %d chunks", len(s.chunks))
			}
			if !s.committed {
				if s.ctx.Err() != context.Canceled {
					t.Fatal("upload left open")
				}
				return
			}
			var data strings.Builder
			for _, chunk := range s.chunks {
				data.Write(chunk.GetContent())
			}
			var rep map[string]string
			if data.String() != tc.data || json.Unmarshal(w.Body.Bytes(), &rep) != nil || rep["fileID"] != "test" {
				t.Fatalf("invalid content or response: %s", w.Body)
			}
		})
	}
}
