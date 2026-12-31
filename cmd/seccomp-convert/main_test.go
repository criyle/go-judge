package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	seccompprofile "github.com/criyle/go-judge/seccomp"
	"github.com/criyle/go-seccomp"
	"golang.org/x/sys/unix"
)

func TestStrictSyscallsAreExcluded(t *testing.T) {
	names := validNames([]string{
		"read",
		"personality",
		"process_vm_readv",
		"process_vm_writev",
		"ptrace",
	}, seccomp.AMD64)
	if len(names) != 1 || names[0] != "read" {
		t.Fatalf("unexpected allowed names: %v", names)
	}
}

func TestInitKillAllowedOnce(t *testing.T) {
	for _, names := range [][]string{{"read"}, {"read", "kill"}} {
		groups := generatePolicy([]group{{Names: names, Action: "SCMP_ACT_ALLOW"}}, targetArchitectures[0])
		count := 0
		for _, g := range groups {
			if slices.Contains(g.names, "kill") {
				count++
			}
		}
		if count != 1 {
			t.Errorf("input %v: got %d kill groups", names, count)
		}
	}
}

func TestIoctlAllowlist(t *testing.T) {
	input := []group{
		{Names: []string{"ioctl", "read"}, Action: "SCMP_ACT_ALLOW"},
		{Names: []string{"ioctl"}, Action: "SCMP_ACT_ALLOW", Args: []arg{{Index: 1, Op: "SCMP_CMP_EQ", Value: unix.TIOCSWINSZ}}},
	}
	want := []uint64{unix.TCGETS, unix.TCGETS2, unix.TIOCSCTTY, unix.TIOCGPGRP, unix.TIOCGWINSZ, unix.TIOCINQ, 0x5421, 0x5451}
	for _, target := range targetArchitectures {
		var got []uint64
		for _, g := range generatePolicy(input, target) {
			if slices.Contains(g.names, "ioctl") || g.name == "ioctl" {
				t.Fatalf("%s: unexpected ioctl rule outside allowlist: %+v", target.name, g)
			}
			for _, c := range g.conditions {
				if c.name != "ioctl" {
					continue
				}
				if len(c.args) != 1 || c.args[0].Index != 1 || c.args[0].Op != "SCMP_CMP_EQ" || !c.args[0].low32 {
					t.Fatalf("%s: invalid ioctl condition: %+v", target.name, c)
				}
				got = append(got, c.args[0].Value)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: ioctl requests %#x, want %#x", target.name, got, want)
		}
	}
}

func TestSocketFamilyAllowlist(t *testing.T) {
	policy := generatePolicy(nil, targetArchitectures[0])
	want := map[uint64]bool{
		unix.AF_UNIX:  true,
		unix.AF_INET:  true,
		unix.AF_INET6: true,
	}
	got := make(map[uint64]bool)
	for _, generated := range policy {
		if generated.key != "socket-families" {
			continue
		}
		for _, condition := range generated.conditions {
			if condition.name != "socket" || len(condition.args) != 1 || condition.args[0].Index != 0 || condition.args[0].Op != "SCMP_CMP_EQ" {
				t.Fatalf("unexpected socket allow rule: %+v", generated)
			}
			got[condition.args[0].Value] = true
		}
	}
	if len(got) != len(want) {
		t.Fatalf("socket family allowlist = %v, want %v", got, want)
	}
	for family := range want {
		if !got[family] {
			t.Errorf("socket family %d missing from allowlist", family)
		}
	}
	if got[33] {
		t.Error("AF_RXRPC unexpectedly present in socket allowlist")
	}
}

func TestGetpgidOnlyAllowsCurrentProcess(t *testing.T) {
	policy := generatePolicy(nil, targetArchitectures[2])
	for _, generated := range policy {
		if generated.key != "getpgid-self" {
			continue
		}
		if len(generated.conditions) != 1 {
			t.Fatalf("getpgid conditions = %+v, want one self-only condition", generated.conditions)
		}
		condition := generated.conditions[0]
		if condition.name != "getpgid" || len(condition.args) != 1 || condition.args[0].Index != 0 || condition.args[0].Value != 0 || condition.args[0].Op != "SCMP_CMP_EQ" {
			t.Fatalf("getpgid self condition = %+v", condition)
		}
		return
	}
	t.Fatal("self-only getpgid rule was not generated")
}

func TestMultiArgGroupPreservesConjunctionAndMaskedEqZero(t *testing.T) {
	policy := generatePolicy([]group{{
		Names:  []string{"prctl"},
		Action: "SCMP_ACT_ALLOW",
		Args: []arg{
			{Index: 0, Value: 1, Op: "SCMP_CMP_EQ"},
			{Index: 1, Value: 0x10, ValueTwo: 0, Op: "SCMP_CMP_MASKED_EQ"},
		},
	}}, targetArchitectures[0])
	var matched []generatedGroup
	for _, g := range policy {
		if g.name == "prctl" {
			matched = append(matched, g)
		}
	}
	if len(matched) != 1 || len(matched[0].args) != 2 {
		t.Fatalf("expected 1 conjunctive prctl group with 2 args, got %+v", matched)
	}
	var buf bytes.Buffer
	writeArgs(&buf, matched[0].name, matched[0].args, "")
	if !strings.Contains(buf.String(), "operation: BitsNotSet") {
		t.Fatalf("expected BitsNotSet for SCMP_CMP_MASKED_EQ valueTwo=0, got:\n%s", buf.String())
	}
}

func TestRejectUnsupportedArgs(t *testing.T) {
	for _, args := range []string{
		`[{"index":0,"op":"SCMP_CMP_MASKED_EQ","value":3,"valueTwo":4}]`,
		`[{"index":0,"op":"SCMP_CMP_EQ"},{"index":0,"op":"SCMP_CMP_EQ"}]`,
	} {
		g := group{Action: "SCMP_ACT_ALLOW"}
		if err := json.Unmarshal([]byte(args), &g.Args); err != nil {
			t.Fatal(err)
		}
		if validateArgs([]group{g}) == nil {
			t.Errorf("accepted unsupported arguments %s", args)
		}
	}
}

func TestFileTransfersNeverAllowed(t *testing.T) {
	names := []string{"copy_file_range", "sendfile", "sendfile64", "splice", "tee", "vmsplice"}
	for _, target := range targetArchitectures {
		if got := validNames(names, target.name); len(got) != 0 {
			t.Errorf("%s allows %v", target.name, got)
		}
	}
}

func TestMaskedEqualValue(t *testing.T) {
	g := group{Action: "SCMP_ACT_ALLOW", Args: []arg{{Index: 1, Op: "SCMP_CMP_MASKED_EQ", Value: 15, ValueTwo: 3}}}
	if err := validateArgs([]group{g}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	writeArgs(&buf, "prctl", g.Args, "")
	if !strings.Contains(buf.String(), "operation: MaskedEqual\n          value: 3\n          mask: 15") {
		t.Fatal(buf.String())
	}
}

func TestEmbeddedProfileUpToDate(t *testing.T) {
	input, err := os.ReadFile("../../seccomp/moby-default.json")
	if err != nil {
		t.Fatal(err)
	}
	var p profile
	if err := json.Unmarshal(input, &p); err != nil {
		t.Fatal(err)
	}
	if err := validateArgs(p.Syscalls); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	writeProfile(&got, p.Syscalls)
	if !bytes.Equal(got.Bytes(), seccompprofile.DefaultProfile) {
		t.Fatal("embedded profile is stale: run go run ./cmd/seccomp-convert from the repository root")
	}
}

func TestConditionalAllowsFirst(t *testing.T) {
	args := []arg{{Op: "SCMP_CMP_EQ", Value: 1}}
	groups := []generatedGroup{
		{names: []string{"read"}},
		{name: "ioctl", args: args},
		{names: []string{"write"}},
		{conditions: []generatedCondition{{name: "socket", args: args}}},
	}
	var got, want bytes.Buffer
	writePolicyGroups(&got, groups, "    ")
	writeArgs(&want, "ioctl", args, "    ")
	writeConditions(&want, groups[3].conditions, "    ")
	writeNames(&want, []string{"read"}, "    ")
	writeNames(&want, []string{"write"}, "    ")
	if got.String() != want.String() {
		t.Fatalf("expected conditional allows first, preserving order within each kind:\n%s", got.String())
	}
}
