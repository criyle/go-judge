// Command executorclient is used to test executor server's grpc call
package main

import (
	"context"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/criyle/go-judge/cmd/internal/httpapi"
	"github.com/criyle/go-judge/pb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

var (
	addr    = flag.String("addr", ":7755", "Rest api server addr")
	srvAddr = flag.String("srvaddr", "localhost:5051", "GRPC server addr")
)

type execProxy struct {
	client pb.ExecutorClient
}

func grpcHTTPStatus(err error) int {
	switch status.Code(err) {
	case codes.InvalidArgument:
		return http.StatusBadRequest
	case codes.NotFound:
		return http.StatusNotFound
	case codes.Unauthenticated:
		return http.StatusUnauthorized
	case codes.PermissionDenied:
		return http.StatusForbidden
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests
	case codes.Canceled:
		return 499
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout
	case codes.Unavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func respond(w http.ResponseWriter, msg proto.Message, err error) {
	if err != nil {
		w.WriteHeader(grpcHTTPStatus(err))
		return
	}
	b, err := protojson.Marshal(msg)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(b)
}

func (p *execProxy) Exec(w http.ResponseWriter, r *http.Request) {
	req := new(pb.Request)
	b, err := io.ReadAll(r.Body)
	if err != nil || protojson.Unmarshal(b, req) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	rep, err := p.client.Exec(r.Context(), req)
	respond(w, rep, err)
}

func (p *execProxy) FileList(w http.ResponseWriter, r *http.Request) {
	rep, err := p.client.FileList(r.Context(), &emptypb.Empty{})
	respond(w, rep, err)
}

func (p *execProxy) FileGet(w http.ResponseWriter, r *http.Request) {
	rep, err := p.client.FileGet(r.Context(), pb.FileID_builder{FileID: r.PathValue("fid")}.Build())
	respond(w, rep, err)
}

func (p *execProxy) FilePost(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var stream pb.Executor_FileAddStreamClient
	err := httpapi.Upload(r, func(name string, src io.Reader) error {
		var err error
		stream, err = p.client.FileAddStream(ctx)
		if err != nil {
			return err
		}
		for {
			buf := make([]byte, 128<<10)
			n, err := io.ReadFull(src, buf)
			if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
				return err
			}
			if n > 0 || name != "" {
				if sendErr := stream.Send(pb.FileContent_builder{Name: name, Content: buf[:n]}.Build()); sendErr != nil {
					return sendErr
				}
				name = ""
			}
			if err != nil {
				return nil
			}
		}
	})
	if err == httpapi.ErrInvalidUpload {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if err != nil {
		w.WriteHeader(grpcHTTPStatus(err))
		return
	}
	// Close only after the final multipart boundary has been validated.
	rep, err := stream.CloseAndRecv()
	respond(w, rep, err)
}

func (p *execProxy) FileDelete(w http.ResponseWriter, r *http.Request) {
	rep, err := p.client.FileDelete(r.Context(), pb.FileID_builder{FileID: r.PathValue("fid")}.Build())
	respond(w, rep, err)
}

func main() {
	flag.Parse()
	token := os.Getenv("TOKEN")
	opts := []grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}
	if token != "" {
		opts = append(opts, grpc.WithPerRPCCredentials(newTokenAuth(token)))
	}
	conn, err := grpc.NewClient(*srvAddr, opts...)
	if err != nil {
		log.Fatalln("client", err)
	}
	defer conn.Close()
	client := pb.NewExecutorClient(conn)

	p := &execProxy{client: client}

	r := http.NewServeMux()
	r.HandleFunc("POST /exec", p.Exec)
	r.HandleFunc("GET /file", p.FileList)
	r.HandleFunc("GET /file/{fid}", p.FileGet)
	r.HandleFunc("POST /file", p.FilePost)
	r.HandleFunc("DELETE /file/{fid}", p.FileDelete)

	srv := http.Server{Addr: *addr, Handler: r, ReadHeaderTimeout: 10 * time.Second}
	log.Println(srv.ListenAndServe())
}

type tokenAuth struct {
	token string
}

func newTokenAuth(token string) credentials.PerRPCCredentials {
	return &tokenAuth{token: token}
}

// Return value is mapped to request headers.
func (t *tokenAuth) GetRequestMetadata(ctx context.Context, in ...string) (map[string]string, error) {
	return map[string]string{
		"authorization": "Bearer " + t.token,
	}, nil
}

func (*tokenAuth) RequireTransportSecurity() bool {
	return false
}
