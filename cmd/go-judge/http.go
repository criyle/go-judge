package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
)

func tokenAuth(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	bearer := "Bearer " + token
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != bearer {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Track the actual response while preserving WebSocket upgrades and sendfile.
type httpResponse struct {
	http.ResponseWriter
	status int
	size   int64
}

func (w *httpResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *httpResponse) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
	if w.status == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		w.status = code
	}
}
func (w *httpResponse) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.size += int64(n)
	return n, err
}
func (w *httpResponse) ReadFrom(src io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := io.Copy(w.ResponseWriter, src)
	w.size += n
	return n, err
}
func (w *httpResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.status = http.StatusSwitchingProtocols
	}
	return conn, rw, err
}

func httpMiddleware(next http.Handler, log *zap.Logger, metrics bool) http.Handler {
	if metrics {
		registerHTTPMetrics()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		resp := &httpResponse{ResponseWriter: w}
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				log.Error("HTTP panic", zap.Any("panic", v), zap.Stack("stack"))
				if resp.status != 0 {
					panic(http.ErrAbortHandler)
				}
				resp.WriteHeader(http.StatusInternalServerError)
			}
			if resp.status == 0 {
				resp.status = http.StatusOK
			}
			elapsed := time.Since(start)
			if metrics {
				observeHTTP(r, resp, elapsed)
			}
			if ce := log.Check(zap.InfoLevel, r.URL.Path); ce != nil {
				ce.Write(zap.Int("status", resp.status), zap.String("method", r.Method), zap.String("path", r.URL.Path), zap.String("remote", r.RemoteAddr), zap.String("user-agent", r.UserAgent()), zap.Duration("latency", elapsed))
			}
		}()
		next.ServeHTTP(resp, r)
	})
}

// Keep the legacy metric names and route labels for existing dashboards.
var (
	httpRequests        = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "gin_requests_total", Help: "HTTP requests processed."}, []string{"code", "method", "handler", "host", "url"})
	httpDuration        = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "gin_request_duration_seconds", Help: "HTTP request latency in seconds."}, []string{"code", "method", "url"})
	httpRequestSize     = prometheus.NewSummary(prometheus.SummaryOpts{Name: "gin_request_size_bytes", Help: "Approximate HTTP request size in bytes."})
	httpResponseSize    = prometheus.NewSummary(prometheus.SummaryOpts{Name: "gin_response_size_bytes", Help: "HTTP response size in bytes."})
	registerHTTPMetrics = sync.OnceFunc(func() { prometheus.MustRegister(httpRequests, httpDuration, httpRequestSize, httpResponseSize) })
)

func observeHTTP(r *http.Request, w *httpResponse, elapsed time.Duration) {
	code := strconv.Itoa(w.status)
	_, route, _ := strings.Cut(r.Pattern, " ")
	if route == "/file/{fid}" {
		route = "/file/:fid"
	}
	httpRequests.WithLabelValues(code, r.Method, r.Pattern, r.Host, route).Inc()
	httpDuration.WithLabelValues(code, r.Method, route).Observe(elapsed.Seconds())
	size := len(r.Method) + len(r.URL.Path) + len(r.Proto) + len(r.Host)
	for key, values := range r.Header {
		size += len(key)
		for _, v := range values {
			size += len(v)
		}
	}
	httpRequestSize.Observe(float64(size) + float64(max(0, r.ContentLength)))
	httpResponseSize.Observe(float64(w.size))
}
