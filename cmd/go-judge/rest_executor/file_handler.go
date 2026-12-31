package restexecutor

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"

	"github.com/criyle/go-judge/cmd/internal/httpapi"
	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/filestore"
)

type fileHandle struct {
	fs filestore.FileStore
}

// NewFileHandle creates a new file handle
func NewFileHandle(fs filestore.FileStore) Register {
	return &fileHandle{
		fs: fs,
	}
}

func (f *fileHandle) Register(r *http.ServeMux) {
	// File handle
	r.HandleFunc("GET /file", f.fileGet)
	r.HandleFunc("POST /file", f.filePost)
	r.HandleFunc("GET /file/{fid}", f.fileIDGet)
	r.HandleFunc("DELETE /file/{fid}", f.fileIDDelete)
}

func (f *fileHandle) fileGet(w http.ResponseWriter, req *http.Request) {
	ids := f.fs.List()
	writeJSON(w, http.StatusOK, ids)
}

func (f *fileHandle) filePost(w http.ResponseWriter, req *http.Request) {
	var name, path string
	committed := false
	defer func() {
		if !committed && path != "" {
			os.Remove(path)
		}
	}()
	err := httpapi.Upload(req, func(filename string, src io.Reader) error {
		sf, err := f.fs.New()
		if err != nil {
			return err
		}
		name, path = filename, sf.Name()
		_, err = io.Copy(sf, src)
		return errors.Join(err, sf.Close())
	})
	if errors.Is(err, httpapi.ErrInvalidUpload) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	id, err := f.fs.Add(name, path)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	committed = true
	writeJSON(w, http.StatusOK, id)
}

func (f *fileHandle) fileIDGet(w http.ResponseWriter, req *http.Request) {
	name, file := f.fs.Get(req.PathValue("fid"))
	if file == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if typ := mime.TypeByExtension(filepath.Ext(name)); typ != "" {
		w.Header().Set("Content-Type", typ)
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	if fi, ok := file.(*envexec.FileInput); ok {
		http.ServeFile(w, req, fi.Path)
		return
	}
	r, err := envexec.FileToReader(file)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer r.Close()
	if _, err := io.Copy(w, r); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func (f *fileHandle) fileIDDelete(w http.ResponseWriter, req *http.Request) {
	if !f.fs.Remove(req.PathValue("fid")) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
}
