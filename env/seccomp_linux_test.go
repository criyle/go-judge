package env

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"go.uber.org/zap"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

func TestEmbeddedDefaultSeccompProfileBuilds(t *testing.T) {
	filter, err := readSeccompConf("")
	if err != nil {
		t.Fatalf("read embedded seccomp profile: %v", err)
	}
	if len(filter) == 0 {
		t.Fatal("embedded seccomp profile produced an empty filter")
	}
}

func TestSeccompCanBeForceDisabled(t *testing.T) {
	filter, err := prepareSeccomp(Config{NoSeccomp: true}, zap.NewNop())
	if err != nil {
		t.Fatalf("force-disabled seccomp returned an error: %v", err)
	}
	if filter != nil {
		t.Fatal("force-disabled seccomp returned a filter")
	}
}

func TestDefaultSeccompProfileBuilds(t *testing.T) {
	filter, err := readSeccompConf(filepath.Join("..", "seccomp", "moby.yaml"))
	if err != nil {
		t.Fatalf("read default seccomp profile: %v", err)
	}
	if len(filter) == 0 {
		t.Fatal("default seccomp profile produced an empty filter")
	}
}

func TestMissingSeccompOverrideFails(t *testing.T) {
	if _, err := readSeccompConf(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("missing seccomp override unexpectedly succeeded")
	}
}

func TestSeccompTransferErrnos(t *testing.T) {
	checkSeccompErrnos(t, "", map[string]unix.Errno{
		"copy_file_range": unix.ENOSYS,
		"sendfile":        unix.EINVAL,
		"sendfile64":      unix.EINVAL,
		"splice":          unix.EINVAL,
		"tee":             unix.EPERM,
		"vmsplice":        unix.EPERM,
	})
}

func TestSeccompGroupErrno(t *testing.T) {
	info, err := arch.GetInfo("")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "profile.yaml")
	write := func(rule string) {
		t.Helper()
		profile := fmt.Sprintf(`default_action: allow
base:
  syscalls:
    - names: [read]
      action: errno
    - names: [write]
      action: errno
      errno: EPERM
architectures:
  %s:
    syscalls:
      - names_with_args:
          - name: close
            arguments:
              - argument: 0
                operation: Equal
                value: 0
        %s
`, info.Name, rule)
		if err := os.WriteFile(path, []byte(profile), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("action: errno\n        errno: EACCES")
	checkSeccompErrnos(t, path, map[string]unix.Errno{"read": unix.EPERM, "write": unix.EPERM, "close": unix.EACCES})
	for _, rule := range []string{
		"action: allow\n        errno: EPERM",
		"action: errno\n        errno: UNKNOWN",
		"action: errno\n        errno: 0",
		"action: errno\n        errno: ''",
	} {
		write(rule)
		if _, err := readSeccompConf(path); err == nil {
			t.Errorf("accepted invalid rule %q", rule)
		}
	}
}

// Run the actual compiled filter without installing it or making any syscalls.
func checkSeccompErrnos(t *testing.T, path string, expected map[string]unix.Errno) {
	t.Helper()
	filter, err := readSeccompConf(path)
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]bpf.RawInstruction, len(filter))
	for i, f := range filter {
		raw[i] = bpf.RawInstruction{Op: f.Code, Jt: f.Jt, Jf: f.Jf, K: f.K}
	}
	ins, ok := bpf.Disassemble(raw)
	if !ok {
		t.Fatal("invalid BPF")
	}
	vm, err := bpf.NewVM(ins)
	if err != nil {
		t.Fatal(err)
	}
	info, err := arch.GetInfo("")
	if err != nil {
		t.Fatal(err)
	}
	for name, errno := range expected {
		nr, ok := info.SyscallNames[name]
		if !ok {
			continue
		}
		data := make([]byte, 64)
		binary.BigEndian.PutUint32(data, uint32(nr))
		binary.BigEndian.PutUint32(data[4:], uint32(info.ID))
		got, err := vm.Run(data)
		want := uint32(seccomp.ActionErrno) | uint32(errno)
		if err != nil || uint32(got) != want {
			t.Errorf("%s: got %#x, %v, want %#x", name, got, err, want)
		}
	}
}
