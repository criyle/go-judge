package worker

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/filestore"
)

func TestRejectInvalidTransferLimits(t *testing.T) {
	for _, tc := range []struct {
		commands int
		in, out  PipeIndex
	}{
		{1, PipeIndex{Fd: 1}, PipeIndex{}},
		{2, PipeIndex{Index: 1}, PipeIndex{Index: 1}},
		{2, PipeIndex{Index: -1}, PipeIndex{}},
		{2, PipeIndex{}, PipeIndex{Index: 2}},
		{2, PipeIndex{Fd: -1}, PipeIndex{}},
	} {
		req := &Request{RequestID: "test", Cmd: make([]Cmd, tc.commands), PipeMapping: []PipeMap{{In: tc.in, Out: tc.out, TransferLimit: 1}}}
		res := (&worker{}).workDoCmd(t.Context(), req, "")
		if !errors.Is(res.Error, ErrInvalidRequest) || !strings.Contains(res.Error.Error(), "pipeMapping[0]") || res.RequestID != req.RequestID {
			t.Fatalf("%+v: unexpected response %+v", tc, res)
		}
		req.PipeMapping[0].TransferLimit = 0
		if err := req.validateTransferLimits(); err != nil {
			t.Fatalf("unlimited mapping validation changed: %v", err)
		}
	}
}

func TestPipeTransferResult(t *testing.T) {
	pipes := []PipeMap{{Name: "capture", TransferLimit: 1}}
	if !preparePipeNames(pipes, 1)[0]["capture"] {
		t.Fatal("missing copy from implicitly proxied pipe")
	}
	res := (&worker{}).convertResult(envexec.Result{Status: envexec.StatusOutputLimitExceeded, ExitOrder: -1}, Cmd{})
	if res.Status != envexec.StatusOutputLimitExceeded || res.ExitOrder != -1 {
		t.Fatalf("lost pipe limit result: %+v", res)
	}
}

type failingFileStore struct{}

func (failingFileStore) Add(name, path string) (string, error) { return "", errors.New("add failed") }
func (failingFileStore) Remove(string) bool                    { return false }
func (failingFileStore) Get(string) (string, envexec.File)     { return "", nil }
func (failingFileStore) List() map[string]string               { return nil }
func (failingFileStore) New() (*os.File, error)                { return nil, errors.New("not implemented") }
func (failingFileStore) Close() error                          { return nil }

func TestConvertResultClosesCachedFileOnAddFailure(t *testing.T) {
	tmp, err := os.CreateTemp(t.TempDir(), "cached-out-*")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}

	w := &worker{fs: failingFileStore{}}
	res := w.convertResult(envexec.Result{
		Files: map[string]*os.File{"out": tmp},
	}, Cmd{
		CopyOutCached: []CmdCopyOutFile{{Name: "out"}},
	})

	if res.Status != envexec.StatusFileError {
		t.Fatalf("expected status %v, got %v", envexec.StatusFileError, res.Status)
	}
	if res.Error != "add failed" {
		t.Fatalf("expected add failure, got %q", res.Error)
	}
	if _, err := os.Stat(tmp.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cached file still on disk: %v", err)
	}
	if _, err := tmp.Stat(); err == nil {
		t.Fatal("expected cached file to be closed on add failure")
	}
}

func TestDiscardUndeliveredOutput(t *testing.T) {
	store := filestore.NewFileLocalStore(t.TempDir())
	defer store.Close()
	files := map[string]*os.File{}
	for _, name := range []string{"cached", "inline"} {
		f, err := store.New()
		if err != nil {
			t.Fatal(err)
		}
		files[name] = f
	}
	w := worker{fs: store}
	r := w.convertResult(envexec.Result{Files: files}, Cmd{CopyOutCached: []CmdCopyOutFile{{Name: "cached"}}})
	if len(r.FileIDs) != 1 || len(r.Files) != 1 {
		t.Fatal("expected one cached and one inline file")
	}
	Response{Results: []Result{r}, store: store}.Discard()
	if got := store.List(); len(got) != 0 {
		t.Fatalf("orphaned files: %v", got)
	}
	if _, err := files["inline"].Stat(); err == nil {
		t.Fatal("inline file still open")
	}
}
