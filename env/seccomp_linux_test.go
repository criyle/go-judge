package env

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	seccompprofile "github.com/criyle/go-judge/seccomp"
	"github.com/criyle/go-seccomp"
	"go.uber.org/zap"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

var auditID = map[seccomp.Arch]uint32{
	seccomp.AMD64: unix.AUDIT_ARCH_X86_64,
	seccomp.I386:  unix.AUDIT_ARCH_I386,
	seccomp.ARM:   unix.AUDIT_ARCH_ARM,
	seccomp.ARM64: unix.AUDIT_ARCH_AARCH64,
}

func TestSeccompArgumentSpelling(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.yaml")
	want, err := readSeccompConf("")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{-1, 1} {
		input := bytes.Replace(seccompprofile.DefaultProfile, []byte("position:"), []byte("argument:"), n)
		if err := os.WriteFile(path, input, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readSeccompConf(path)
		if n == 1 {
			if err == nil {
				t.Fatal("mixed argument spellings accepted")
			}
		} else if err != nil || !slices.Equal(got.base, want.base) || !slices.Equal(got.workload, want.workload) {
			t.Fatalf("legacy argument profile differs: %v", err)
		}
	}
}

func TestEmbeddedDefaultSeccompProfileBuilds(t *testing.T) {
	filter, err := readSeccompConf("")
	if err != nil {
		t.Fatalf("read embedded seccomp profile: %v", err)
	}
	if len(filter.base) == 0 || len(filter.workload) == 0 {
		t.Fatal("embedded seccomp profile produced an empty filter")
	}
}

func TestSeccompCanBeForceDisabled(t *testing.T) {
	filter, err := prepareSeccomp(Config{NoSeccomp: true}, zap.NewNop())
	if err != nil {
		t.Fatalf("force-disabled seccomp returned an error: %v", err)
	}
	if filter.base != nil || filter.workload != nil {
		t.Fatal("force-disabled seccomp returned a filter")
	}
}

func TestDefaultSeccompProfileBuilds(t *testing.T) {
	filter, err := readSeccompConf(filepath.Join("..", "seccomp", "moby.yaml"))
	if err != nil {
		t.Fatalf("read default seccomp profile: %v", err)
	}
	if len(filter.base) == 0 || len(filter.workload) == 0 {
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
	info, err := seccomp.Native()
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
`, info, rule)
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
func seccompTestVM(t *testing.T, path string) (*bpf.VM, seccomp.Arch) {
	t.Helper()
	filter, err := readSeccompConf(path)
	if err != nil {
		t.Fatal(err)
	}
	arch, err := seccomp.Native()
	if err != nil {
		t.Fatal(err)
	}
	return seccompVM(t, filter.base), arch
}

func seccompVM(t *testing.T, filter []syscall.SockFilter) *bpf.VM {
	t.Helper()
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
	return vm
}

func checkSeccompErrnos(t *testing.T, path string, expected map[string]unix.Errno) {
	t.Helper()
	vm, info := seccompTestVM(t, path)
	for name, errno := range expected {
		nr, ok := info.Number(name)
		if !ok {
			continue
		}
		data := make([]byte, 64)
		binary.BigEndian.PutUint32(data, uint32(nr))
		binary.BigEndian.PutUint32(data[4:], auditID[info])
		got, err := vm.Run(data)
		want := unix.SECCOMP_RET_ERRNO | uint32(errno)
		if err != nil || uint32(got) != want {
			t.Errorf("%s: got %#x, %v, want %#x", name, got, err, want)
		}
	}
}

func TestDefaultSeccompDecisions(t *testing.T) {
	for arch := range auditID {
		t.Run(string(arch), func(t *testing.T) {
			filter, err := compileSeccomp(seccompprofile.DefaultProfile, arch)
			if err != nil {
				t.Fatal(err)
			}
			checkDefaultDecisions(t, seccompVM(t, filter.base), arch)
		})
	}
}

func checkDefaultDecisions(t *testing.T, vm *bpf.VM, info seccomp.Arch) {
	type decision struct {
		name  string
		a, b  uint64
		allow bool
	}
	cases := []decision{
		{"ioctl", 3, unix.TIOCSTI, false},
		{"ioctl", 3, unix.TIOCLINUX, false},
		{"ioctl", 3, 1<<32 | unix.TIOCSTI, false},
		{"ioctl", 3, 1<<32 | unix.TIOCLINUX, false},
		{"ioctl", 3, unix.TIOCSWINSZ, false},
		{"ioctl", 3, 0, false},
		{"ioctl", 3, 0xffffffff, false},
		{"ioctl", 3, 1<<32 | unix.TIOCSWINSZ, false},
		{"socket", unix.AF_UNIX, 0, true},
		{"socket", unix.AF_INET, 0, true},
		{"socket", unix.AF_INET6, 0, true},
		{"socket", unix.AF_PACKET, 0, false},
		{"socketpair", unix.AF_UNIX, 0, true},
		{"socketpair", unix.AF_INET, 0, false},
		{"getpgid", 0, 0, true},
		{"getpgid", 1, 0, false},
		{"clone", 0, 0, true},
		{"kill", 0, 0, true},
		{"ptrace", 0, 0, false},
		{"prctl", unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, false},
		{"prctl", 1<<32 | unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, false},
		{"prctl", unix.PR_GET_SECCOMP, 0, true},
		{"prctl", unix.PR_SET_NO_NEW_PRIVS, 1, true},
		{"prctl", unix.PR_SET_NAME, unix.PR_SET_SECCOMP, true},
	}
	for _, name := range []string{"io_cancel", "io_destroy", "io_getevents", "io_pgetevents", "io_setup", "io_submit"} {
		cases = append(cases, decision{name, 0, 0, false})
	}
	if info == seccomp.I386 || info == seccomp.ARM {
		cases = append(cases, decision{"io_pgetevents_time64", 0, 0, false})
	}
	for _, request := range []uint64{unix.TCGETS, unix.TCGETS2, unix.TIOCSCTTY, unix.TIOCGPGRP, unix.TIOCGWINSZ, unix.TIOCINQ, 0x5421, 0x5451} {
		cases = append(cases, decision{"ioctl", 3, request, true},
			decision{"ioctl", 3, 1<<32 | request, true},
			decision{"ioctl", 3, 0xffffffff00000000 | request, true})
	}
	for _, tc := range cases {
		nr, ok := info.Number(tc.name)
		if !ok {
			t.Fatalf("missing syscall %s", tc.name)
		}
		// x/net/bpf reads big-endian words. Supported targets store the low word first.
		data := make([]byte, 64)
		binary.BigEndian.PutUint32(data, uint32(nr))
		binary.BigEndian.PutUint32(data[4:], auditID[info])
		for i, v := range []uint64{tc.a, tc.b} {
			binary.BigEndian.PutUint32(data[16+8*i:], uint32(v))
			binary.BigEndian.PutUint32(data[20+8*i:], uint32(v>>32))
		}
		got, err := vm.Run(data)
		want := unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
		if tc.allow {
			want = unix.SECCOMP_RET_ALLOW
		}
		if err != nil || uint32(got) != want {
			t.Errorf("%s(%d,%d): got %#x, %v, want %#x", tc.name, tc.a, tc.b, got, err, want)
		}
	}
}

func TestARM64Newfstatat(t *testing.T) {
	// Issue #202 broke lstat on stdout. Use the ABI number directly so
	// this also catches a missing or incorrect syscall name mapping.
	f, err := compileSeccomp(seccompprofile.DefaultProfile, seccomp.ARM64)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 64)
	binary.BigEndian.PutUint32(data, 79)
	binary.BigEndian.PutUint32(data[4:], unix.AUDIT_ARCH_AARCH64)
	for layer, filter := range map[string][]syscall.SockFilter{"base": f.base, "workload": f.workload} {
		if got, err := seccompVM(t, filter).Run(data); err != nil || got != unix.SECCOMP_RET_ALLOW {
			t.Errorf("%s: newfstatat returned %#x, %v, want allow", layer, got, err)
		}
	}
}

func TestLegacyARM64Profile(t *testing.T) {
	current := []byte(`default_action: errno
architectures:
  aarch64:
    syscalls:
      - names: [newfstatat, read]
        action: allow
`)
	legacy := bytes.Replace(current, []byte("newfstatat"), []byte("fstatat, clock_gettime64, futex_time64"), 1)
	want, err := compileSeccomp(current, seccomp.ARM64)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileSeccomp(legacy, seccomp.ARM64)
	if err != nil || !slices.Equal(got.base, want.base) || !slices.Equal(got.workload, want.workload) {
		t.Fatalf("legacy ARM64 decisions differ: %v", err)
	}
	separate := bytes.Replace(current, []byte("    syscalls:"), []byte(`    syscalls:
      - names: [clock_gettime64, futex_time64]
        action: allow`), 1)
	got, err = compileSeccomp(separate, seccomp.ARM64)
	if err != nil || !slices.Equal(got.base, want.base) {
		t.Fatalf("standalone legacy time64 group changed policy: %v", err)
	}
	for _, bad := range [][]byte{
		bytes.Replace(separate, []byte("[clock_gettime64, futex_time64]"), []byte("[]"), 1),
		bytes.Replace(legacy, []byte("action: allow"), []byte("action: errno"), 1),
		bytes.Replace(legacy, []byte("clock_gettime64"), []byte("unknown_time64"), 1),
		bytes.Replace(legacy, []byte("clock_gettime64"), []byte("newfstatat"), 1),
	} {
		if _, err := compileSeccomp(bad, seccomp.ARM64); err == nil {
			t.Fatalf("accepted invalid profile %s", bad)
		}
	}
}

func TestSeccompOrderedGroups(t *testing.T) {
	profile := []byte(`default_action: errno
base:
  syscalls:
    - action: errno
      errno: EACCES
      names_with_args:
        - name: read
          arguments:
            - position: 0
              operation: Equal
              value: 1
            - position: 2
              operation: MaskedEqual
              mask: 15
              value: 3
architectures:
  x86_64:
    syscalls:
      - names: [read]
        action: allow
`)
	f, err := compileSeccomp(profile, seccomp.AMD64)
	if err != nil {
		t.Fatal(err)
	}
	vm := seccompVM(t, f.base)
	for _, tc := range []struct{ fd, count, want uint32 }{
		{1, 19, unix.SECCOMP_RET_ERRNO | uint32(unix.EACCES)},
		{1, 4, unix.SECCOMP_RET_ALLOW},
		{2, 3, unix.SECCOMP_RET_ALLOW},
	} {
		data := make([]byte, 64) // amd64 read is syscall 0
		binary.BigEndian.PutUint32(data[4:], unix.AUDIT_ARCH_X86_64)
		binary.BigEndian.PutUint32(data[16:], tc.fd)
		binary.BigEndian.PutUint32(data[32:], tc.count)
		got, err := vm.Run(data)
		if err != nil || uint32(got) != tc.want {
			t.Fatalf("%+v: got %#x %v", tc, got, err)
		}
	}
	for _, bad := range []struct{ from, to string }{
		{"position: 2", "positon: 2"},
		{"position: 2", "position: 6"},
		{"position: 2", "position: null"},
		{"position: 2", "position: 1.75"},
		{"position: 2", "position: 4294967296"},
		{"errno: EACCES", "errno: null"},
		{"value: 1", "value: null"},
		{"value: 1", "value: 1.5"},
		{"value: 1", "value: 18446744073709551616"},
		{"value: 1", "value: -1"},
		{"value: 1", "value: \"1\""},
		{"mask: 15", "mask: 15.1"},
		{"mask: 15", "mask: null"},
		{"position: 2", "argument: 2"},
		{"mask: 15", "mask: 1"},
		{"mask: 15", ""},
		{"operation: Equal", "operation: unknown"},
		{"action: allow", "action: unknown"},
		{"action: allow", "action: allow\n        action: errno"},
		{"action: allow", "action: allow\n---\n{}"},
	} {
		input := bytes.Replace(profile, []byte(bad.from), []byte(bad.to), 1)
		if filter, err := compileSeccomp(input, seccomp.AMD64); err == nil || filter != nil {
			t.Errorf("accepted invalid replacement %+v", bad)
		}
	}
}

func TestSeccompIntegerFields(t *testing.T) {
	const profile = `default_action: errno
base:
  syscalls:
    - action: allow
      names: [write]
architectures:
  x86_64: {}
  aarch64:
    syscalls:
      - action: allow
        names_with_args:
          - name: read
            arguments:
              - {argument: 5, operation: MaskedEqual, mask: &all 0xffff_ffff_ffff_ffff, value: *all}
`
	for _, arch := range []seccomp.Arch{seccomp.AMD64, seccomp.ARM64} {
		if _, err := compileSeccomp([]byte(profile), arch); err != nil {
			t.Fatal(err)
		}
		for field, invalid := range map[string]string{"argument: 5": "argument: null", "mask: &all 0xffff_ffff_ffff_ffff": "mask: &all null", "value: *all": "value: null"} {
			input := bytes.Replace([]byte(profile), []byte(field), []byte(invalid), 1)
			if _, err := compileSeccomp(input, arch); err == nil {
				t.Errorf("%s accepted null %s", arch, field)
			}
		}
	}
}

func TestSeccompConditionWidth(t *testing.T) {
	profile := []byte(`default_action: errno
base:
  syscalls:
    - action: allow
      names_with_args:
        - name: read
          arguments:
            - {position: 0, width: 32, operation: Equal, value: 0xffffffff}
            - {position: 2, width: 64, operation: Equal, value: 0x100000001}
architectures: {x86_64: {}, i386: {}, arm: {}, aarch64: {}}
`)
	omitted := bytes.Replace(profile, []byte("width: 64, "), nil, 1)
	for arch, audit := range auditID {
		t.Run(string(arch), func(t *testing.T) {
			filter, err := compileSeccomp(profile, arch)
			if err != nil {
				t.Fatal(err)
			}
			defaultFilter, err := compileSeccomp(omitted, arch)
			if err != nil || !slices.Equal(filter.base, defaultFilter.base) {
				t.Fatalf("omitted width differs from width 64: %v", err)
			}
			vm := seccompVM(t, filter.base)
			nr, ok := arch.Number("read")
			if !ok {
				t.Fatal("missing read")
			}
			for _, tc := range []struct {
				fd, count uint64
				allow     bool
			}{
				{0xffffffff, 0x100000001, true},
				{0xffffffffffffffff, 0x100000001, true},
				{0xffffffff, 1, false},
				{0xfffffffe, 0x100000001, false},
			} {
				data := make([]byte, 64)
				binary.BigEndian.PutUint32(data, nr)
				binary.BigEndian.PutUint32(data[4:], audit)
				binary.BigEndian.PutUint32(data[16:], uint32(tc.fd))
				binary.BigEndian.PutUint32(data[20:], uint32(tc.fd>>32))
				binary.BigEndian.PutUint32(data[32:], uint32(tc.count))
				binary.BigEndian.PutUint32(data[36:], uint32(tc.count>>32))
				want := unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
				if tc.allow {
					want = unix.SECCOMP_RET_ALLOW
				}
				if got, err := vm.Run(data); err != nil || uint32(got) != want {
					t.Errorf("%+v: got %#x, %v, want %#x", tc, got, err, want)
				}
			}
		})
	}
}

func TestSeccompWidthValidation(t *testing.T) {
	const profile = `default_action: errno
base:
  syscalls:
    - action: allow
      names: [write]
architectures:
  x86_64: {}
  aarch64:
    syscalls:
      - action: allow
        names_with_args:
          - name: read
            arguments:
              - {argument: 0, width: 32, operation: MaskedEqual, mask: 0xffffffff, value: 1}
`
	for _, arch := range []seccomp.Arch{seccomp.AMD64, seccomp.ARM64} {
		if _, err := compileSeccomp([]byte(profile), arch); err != nil {
			t.Fatal(err)
		}
		for _, bad := range []struct{ from, to string }{
			{"width: 32", "width: 0"},
			{"width: 32", "width: 16"},
			{"width: 32", "width: 128"},
			{"width: 32", "width: -32"},
			{"width: 32", "width: 32.0"},
			{"width: 32", "width: '32'"},
			{"width: 32", "width: null"},
			{"width: 32", "width: true"},
			{"width: 32", "width: 32, width: 64"},
			{"value: 1", "value: 4294967296"},
			{"mask: 0xffffffff", "mask: 0x100000001"},
		} {
			input := bytes.Replace([]byte(profile), []byte(bad.from), []byte(bad.to), 1)
			if filter, err := compileSeccomp(input, arch); err == nil || filter != nil {
				t.Errorf("%s accepted %+v", arch, bad)
			}
		}
	}
}

func TestWorkloadSeccompDecisions(t *testing.T) {
	legacy, _, ok := bytes.Cut(seccompprofile.DefaultProfile, []byte("workload:"))
	if !ok {
		t.Fatal("missing workload")
	}
	for arch := range auditID {
		t.Run(string(arch), func(t *testing.T) {
			f, err := compileSeccomp(seccompprofile.DefaultProfile, arch)
			if err != nil {
				t.Fatal(err)
			}
			old, err := compileSeccomp(legacy, arch)
			if err != nil || old.workload != nil || !slices.Equal(old.base, f.base) {
				t.Fatalf("single-layer profile changed: %v", err)
			}
			base, work := seccompVM(t, f.base), seccompVM(t, f.workload)
			check := func(name string, a, b uint32, errno unix.Errno) {
				t.Helper()
				nr, ok := arch.Number(name)
				if !ok {
					t.Fatal(name)
				}
				data := make([]byte, 64)
				binary.BigEndian.PutUint32(data, uint32(nr))
				binary.BigEndian.PutUint32(data[4:], auditID[arch])
				binary.BigEndian.PutUint32(data[16:], a)
				binary.BigEndian.PutUint32(data[24:], b)
				if got, err := base.Run(data); err != nil || got != unix.SECCOMP_RET_ALLOW {
					t.Errorf("init %s: %#x %v", name, got, err)
				}
				want := uint32(unix.SECCOMP_RET_ALLOW)
				if errno != 0 {
					want = unix.SECCOMP_RET_ERRNO | uint32(errno)
				}
				if got, err := work.Run(data); err != nil || uint32(got) != want {
					t.Errorf("workload %s(%#x,%#x): %#x %v, want %#x", name, a, b, got, err, want)
				}
			}
			check("clone3", 0, 0, unix.ENOSYS)
			check("unshare", 0, 0, unix.EPERM)
			for _, flag := range []uint32{
				unix.CLONE_NEWCGROUP, unix.CLONE_NEWIPC, unix.CLONE_NEWNET, unix.CLONE_NEWNS,
				unix.CLONE_NEWPID, unix.CLONE_NEWUSER, unix.CLONE_NEWUTS,
			} {
				check("clone", flag|uint32(unix.SIGCHLD), 0, unix.EPERM)
			}
			check("clone", uint32(unix.SIGCHLD), 0, 0)
			check("clone", unix.CLONE_THREAD|unix.CLONE_VM|unix.CLONE_SIGHAND, 0, 0)
			check("seccomp", unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, unix.EPERM)
			check("seccomp", unix.SECCOMP_GET_ACTION_AVAIL, 0, unix.EPERM)
			check("prctl", unix.PR_GET_SECCOMP, 0, 0)
			check("prctl", unix.PR_SET_NAME, 0, 0)
			for _, req := range []uint32{unix.TCGETS, unix.TCGETS2, unix.TIOCSCTTY, unix.TIOCGPGRP, unix.TIOCGWINSZ, unix.TIOCINQ, 0x5421, 0x5451} {
				check("ioctl", 3, req, 0)
			}
		})
	}
}

func TestWorkloadSeccompConfig(t *testing.T) {
	const initial = "default_action: allow\narchitectures: {x86_64: {syscalls: [{names: [ptrace], action: errno}]}}\nworkload:"
	const valid = `
  default_action: allow
  architectures:
    x86_64:
      syscalls: [{names: [unshare], action: errno, errno: EACCES}]
`
	f, err := compileSeccomp([]byte(initial+valid), seccomp.AMD64)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 64)
	nr, _ := seccomp.AMD64.Number("unshare")
	binary.BigEndian.PutUint32(data, uint32(nr))
	binary.BigEndian.PutUint32(data[4:], auditID[seccomp.AMD64])
	if got, err := seccompVM(t, f.workload).Run(data); err != nil || got != unix.SECCOMP_RET_ERRNO|int(unix.EACCES) {
		t.Fatalf("workload errno: %#x %v", got, err)
	}
	for _, bad := range []string{
		" null", " {}", " []", " {default_action: allow}",
		valid + "  typo: true",
		valid + "  default_action: allow",
		strings.Replace(valid, "x86_64", "arm", 1),
		strings.Replace(valid, "EACCES", "EBADERRNO", 1),
		strings.Replace(valid, "unshare", "typo", 1),
	} {
		if f, err := compileSeccomp([]byte(initial+bad), seccomp.AMD64); err == nil || f != nil {
			t.Errorf("accepted invalid workload %q", bad)
		}
	}
}

func TestWorkloadArgumentSpelling(t *testing.T) {
	base, workload, _ := bytes.Cut(seccompprofile.DefaultProfile, []byte("workload:"))
	mixed := string(base) + "workload:" + strings.ReplaceAll(string(workload), "position:", "argument:")
	if _, err := compileSeccomp([]byte(mixed), seccomp.AMD64); err == nil {
		t.Fatal("accepted mixed argument spellings across layers")
	}
}
