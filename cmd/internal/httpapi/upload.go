// Package httpapi contains HTTP helpers shared by the server and gRPC proxy.
package httpapi

import (
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
)

// Upload streams the first file field to receive. Only commit the result
// after Upload returns successfully, since later parts may be malformed.
func Upload(r *http.Request, receive func(string, io.Reader) error) error {
	typ, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "multipart/form-data" || params["boundary"] == "" {
		return ErrInvalidUpload
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	const maxParts = 1000 // multipart.Reader.ReadForm default
	found := false
	for i := 0; ; i++ {
		part, err := reader.NextPart()
		if err == io.EOF && found {
			return nil
		}
		if err != nil || i >= maxParts {
			return ErrInvalidUpload
		}
		// NextPart drains skipped parts, including duplicate files.
		if found || part.FormName() != "file" || part.FileName() == "" {
			continue
		}
		if err := receive(part.FileName(), uploadReader{part}); err != nil {
			return err
		}
		found = true
	}
}

// ErrInvalidUpload distinguishes request errors from storage or RPC failures.
var ErrInvalidUpload = errors.New("invalid multipart upload")

type uploadReader struct{ *multipart.Part }

func (r uploadReader) Read(b []byte) (int, error) {
	n, err := r.Part.Read(b)
	if err != nil && err != io.EOF {
		return n, ErrInvalidUpload
	}
	return n, err
}
