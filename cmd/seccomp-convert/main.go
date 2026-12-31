// Command seccomp-convert converts the Moby seccomp profile into the
// architecture-aware seccomp YAML format used by go-judge.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/criyle/go-seccomp"
	"golang.org/x/sys/unix"
)

type profile struct {
	DefaultAction   string  `json:"defaultAction"`
	DefaultErrnoRet int     `json:"defaultErrnoRet"`
	Syscalls        []group `json:"syscalls"`
}

type group struct {
	Names  []string `json:"names"`
	Action string   `json:"action"`
	Args   []arg    `json:"args"`
	// Moby uses these for runtime capability and architecture selection. The
	// converter drops capability-dependent rules because go-judge drops
	// capabilities before exec, and resolves architecture selectors while
	// generating each architecture section.
	Includes *selector `json:"includes"`
	Excludes *selector `json:"excludes"`
}

type selector struct {
	Caps   []string `json:"caps"`
	Arches []string `json:"arches"`
}

type arg struct {
	Index    uint32 `json:"index"`
	Value    uint64 `json:"value"`
	ValueTwo uint64 `json:"valueTwo"`
	Op       string `json:"op"`
	low32    bool   // Only for locally generated conditions.
}

type targetArchitecture struct {
	name       seccomp.Arch
	mobyArches map[string]bool
}

type generatedGroup struct {
	key        string
	names      []string
	name       string
	args       []arg
	conditions []generatedCondition
}

type generatedCondition struct {
	name string
	args []arg
}

var targetArchitectures = []targetArchitecture{
	{name: seccomp.AMD64, mobyArches: map[string]bool{"amd64": true}},
	{name: seccomp.I386, mobyArches: map[string]bool{"x86": true}},
	{name: seccomp.ARM64, mobyArches: map[string]bool{"arm64": true}},
	{name: seccomp.ARM, mobyArches: map[string]bool{"arm": true}},
}

// These syscall groups are intentionally stricter than the Moby baseline.
// They add authority or kernel interfaces that submitted programs can do without.
var deniedSyscallGroups = []struct {
	reason string
	names  []string
}{
	{
		// Direct process inspection or modification; these expose another
		// process's memory, credentials, or execution state.
		reason: "cross-process inspection and control",
		names:  []string{"get_robust_list", "process_mrelease", "process_vm_readv", "process_vm_writev", "ptrace"},
	},
	{
		// Alternate executable loading and anonymous executable-file staging
		// broaden fileless payload and loader behavior.
		reason: "fileless executable loading",
		names:  []string{"execveat", "memfd_create", "memfd_secret"},
	},
	{
		// Legacy x86 interfaces are not needed by the supported x86-64 corpus
		// and have a disproportionate amount of compatibility surface.
		reason: "legacy x86 execution state",
		names:  []string{"get_thread_area", "modify_ldt", "set_thread_area"},
	},
	{
		// Device-node creation can expose host devices if capabilities or
		// mounts are ever configured less restrictively.
		reason: "device-node creation",
		names:  []string{"mknod", "mknodat"},
	},
	{
		// Filesystem event monitoring can attach a process to activity outside
		// the files it otherwise needs to access.
		reason: "filesystem event attachment",
		names:  []string{"fanotify_mark"},
	},
	{
		// These can signal, identify, reprioritize, or otherwise affect other
		// processes when the kernel's credential checks permit it. getpgid(0) is
		// allowed separately below because Bash uses it during job-control setup.
		reason: "cross-process signaling and scheduling",
		names:  []string{"getpgid", "getsid", "rt_sigqueueinfo", "rt_tgsigqueueinfo", "sched_setattr", "sched_setparam", "tkill"},
	},
	{
		// Legacy asynchronous I/O is unused and adds another kernel I/O path.
		reason: "legacy asynchronous I/O",
		names:  []string{"io_cancel", "io_destroy", "io_getevents", "io_pgetevents", "io_pgetevents_time64", "io_setup", "io_submit"},
	},
	{
		// These provide alternate filesystem-handle and mount-topology
		// interfaces; ordinary openat/newfstatat cover the observed corpus.
		reason: "alternate filesystem and mount interfaces",
		names:  []string{"listmount", "name_to_handle_at", "openat2", "statmount"},
	},
	{
		// Keep kernel-mediated transfers disabled. Report unsupported file
		// copy operations separately so runtimes can fall back to read/write.
		reason: "kernel-mediated data transfer",
		names:  []string{"copy_file_range", "sendfile", "sendfile64", "splice", "tee", "vmsplice"},
	},
}

var deniedSyscalls = func() map[string]bool {
	denied := make(map[string]bool)
	for _, group := range deniedSyscallGroups {
		for _, name := range group.names {
			denied[name] = true
		}
	}
	// personality is kept separate because it changes the calling process's
	// execution ABI and is already covered by the integration security probe.
	denied["personality"] = true
	return denied
}()

var operations = map[string]string{
	"SCMP_CMP_EQ":        "Equal",
	"SCMP_CMP_NE":        "NotEqual",
	"SCMP_CMP_LT":        "LessThan",
	"SCMP_CMP_LE":        "LessOrEqual",
	"SCMP_CMP_GT":        "GreaterThan",
	"SCMP_CMP_GE":        "GreaterOrEqual",
	"SCMP_CMP_MASKED_EQ": "MaskedEqual",
}

// Validate before truncating the output. Repeated indices have
// runtime-specific semantics and cannot be translated unambiguously.
func validateArgs(groups []group) error {
	for i, g := range groups {
		if g.Action != "SCMP_ACT_ALLOW" {
			continue
		}
		var seen [6]bool
		for _, a := range g.Args {
			if a.Index >= 6 || seen[a.Index] {
				return fmt.Errorf("group %d: invalid or repeated argument index %d", i, a.Index)
			}
			seen[a.Index] = true
			if _, ok := operations[a.Op]; !ok {
				return fmt.Errorf("group %d: unsupported Moby comparison: %s", i, a.Op)
			}
			if a.Op == "SCMP_CMP_MASKED_EQ" && a.ValueTwo&^a.Value != 0 {
				return fmt.Errorf("group %d: SCMP_CMP_MASKED_EQ valueTwo has bits outside the mask", i)
			}
		}
	}
	return nil
}

func main() {
	in := flag.String("input", "seccomp/moby-default.json", "Moby profile")
	out := flag.String("output", "seccomp/moby.yaml", "architecture-aware seccomp YAML profile")
	flag.Parse()

	f, err := os.Open(*in)
	if err != nil {
		fatal(err)
	}
	defer f.Close()

	var p profile
	if err := json.NewDecoder(f).Decode(&p); err != nil {
		fatal(err)
	}

	if err := validateArgs(p.Syscalls); err != nil {
		fatal(err)
	}

	o, err := os.Create(*out)
	if err != nil {
		fatal(err)
	}
	defer func() {
		if err := o.Close(); err != nil {
			fatal(err)
		}
	}()

	writeProfile(o, p.Syscalls)
}

func writeProfile(o io.Writer, syscalls []group) {
	policies := make(map[seccomp.Arch][]generatedGroup, len(targetArchitectures))
	var order []string
	for _, target := range targetArchitectures {
		groups := generatePolicy(syscalls, target)
		policies[target.name] = groups
		for _, group := range groups {
			if !contains(order, group.key) {
				order = append(order, group.key)
			}
		}
	}

	base := make(map[string]generatedGroup)
	for _, key := range order {
		if group, ok := commonGroup(key, policies); ok {
			base[key] = group
		}
	}

	fmt.Fprintln(o, "default_action: errno")
	fmt.Fprintln(o, "base:")
	fmt.Fprintln(o, "  syscalls:")
	fmt.Fprintln(o, "    - names: [copy_file_range]\n      action: errno\n      errno: ENOSYS")
	fmt.Fprintln(o, "    - names: [sendfile, splice]\n      action: errno\n      errno: EINVAL")
	// Match the kernel's int option before Moby's general prctl allow.
	fmt.Fprintf(o, `    # Both launch paths install filters via seccomp(2), never PR_SET_SECCOMP.
    - names_with_args:
        - name: prctl
          arguments:
            - position: 0
              width: 32
              operation: Equal
              value: %d
      action: errno
      errno: EPERM
`, unix.PR_SET_SECCOMP)
	writePolicyGroups(o, commonGroups(order, base), "    ")
	fmt.Fprintln(o, "architectures:")
	for _, target := range targetArchitectures {
		fmt.Fprintf(o, "  %s:\n    syscalls:\n", target.name)
		if _, ok := target.name.Number("sendfile64"); ok {
			fmt.Fprintln(o, "      - names: [sendfile64]\n        action: errno\n        errno: EINVAL")
		}
		writePolicyGroups(o, additionalGroups(order, policies[target.name], base), "      ")
	}
	// CLONE_NEWTIME overlaps the signal byte of legacy clone. It is only
	// meaningful for clone3 and unshare, both handled separately.
	const namespaces = unix.CLONE_NEWCGROUP | unix.CLONE_NEWIPC | unix.CLONE_NEWNET |
		unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWUSER | unix.CLONE_NEWUTS
	fmt.Fprintf(o, `workload:
  default_action: allow
  base:
    syscalls:
      # Let libc fall back to clone, whose flags are visible to seccomp.
      - names: [clone3]
        action: errno
        errno: ENOSYS
      # The launcher has installed the final filter via seccomp(2).
      - names: [unshare, seccomp]
        names_with_args:
          - name: clone
            arguments:
              - position: 0
                operation: BitsSet
                value: %#x
        action: errno
        errno: EPERM
`, namespaces)
}

func generatePolicy(groups []group, target targetArchitecture) []generatedGroup {
	var generated []generatedGroup
	for groupIndex, g := range groups {
		if !includeGroup(g, target) || g.Action != "SCMP_ACT_ALLOW" || len(g.Names) == 0 {
			continue
		}
		if len(g.Args) == 0 {
			names := validNames(g.Names, target.name)
			names = withoutName(names, "socketcall")
			names = withoutName(names, "socket")
			names = withoutName(names, "socketpair")
			// Replace Moby's ioctl rules with the request allowlist below.
			names = withoutName(names, "ioctl")
			if len(names) > 0 {
				generated = append(generated, generatedGroup{
					key:   fmt.Sprintf("group-%d", groupIndex),
					names: names,
				})
			}
			continue
		}
		for _, name := range validNames(g.Names, target.name) {
			// Emit local socket and ioctl restrictions below.
			if name == "socket" || name == "socketpair" || name == "socketcall" || name == "ioctl" {
				continue
			}
			// The container init and the CLONE_INTO_CGROUP path both require
			// unrestricted clone. The init filter is installed only after
			// container setup, so retain namespace-capable clone calls.
			if name == "clone" && len(g.Args) > 0 {
				continue
			}
			// One source rule per syscall. Conditions on distinct arguments
			// must all match before the rule can allow the call.
			generated = append(generated, generatedGroup{
				key:  fmt.Sprintf("group-%d-%s", groupIndex, name),
				name: name,
				args: append([]arg(nil), g.Args...),
			})
		}
	}
	var socketFamilyConditions []generatedCondition
	for _, family := range []struct {
		name  string
		value uint64
	}{
		{name: "AF_UNIX", value: unix.AF_UNIX},
		{name: "AF_INET", value: unix.AF_INET},
		{name: "AF_INET6", value: unix.AF_INET6},
	} {
		if _, ok := target.name.Number("socket"); ok {
			socketFamilyConditions = append(socketFamilyConditions, generatedCondition{
				name: "socket",
				args: []arg{{Index: 0, Value: family.value, Op: "SCMP_CMP_EQ"}},
			})
		}
	}
	if len(socketFamilyConditions) > 0 {
		generated = append(generated, generatedGroup{
			key:        "socket-families",
			conditions: socketFamilyConditions,
		})
	}
	if _, ok := target.name.Number("socketpair"); ok {
		generated = append(generated, generatedGroup{
			key:  "socketpair-AF_UNIX",
			name: "socketpair",
			args: []arg{{Index: 0, Value: unix.AF_UNIX, Op: "SCMP_CMP_EQ"}},
		})
	}
	if _, ok := target.name.Number("ioctl"); ok {
		// Linux takes an unsigned int request. Match its low word so both
		// zero-extended and sign-extended TCGETS2 reach the same rule.
		ioctl := generatedGroup{key: "restricted-ioctl"}
		for _, request := range []uint64{
			0x5401,     // TCGETS
			0x802c542a, // TCGETS2
			0x540e,     // TIOCSCTTY
			0x540f,     // TIOCGPGRP
			0x5413,     // TIOCGWINSZ
			0x541b,     // FIONREAD (TIOCINQ)
			0x5421,     // FIONBIO
			0x5451,     // FIOCLEX
		} {
			ioctl.conditions = append(ioctl.conditions, generatedCondition{
				name: "ioctl",
				args: []arg{{Index: 1, Value: request, Op: "SCMP_CMP_EQ", low32: true}},
			})
		}
		generated = append(generated, ioctl)
	}

	// Seccomp cannot inspect the pointed-to argument array passed through
	// socketcall, so it cannot safely validate socket/socketpair families.
	// Deny those two legacy operations (SYS_SOCKET=1, SYS_SOCKETPAIR=8).
	if _, ok := target.name.Number("socketcall"); ok {
		generated = append(generated, generatedGroup{key: "socketcall", name: "socketcall", args: []arg{
			{Index: 0, Value: 0xffffffff, Op: "SCMP_CMP_LE"},
			{Index: 0, Value: 1, Op: "SCMP_CMP_GT"},
			{Index: 0, Value: 8, Op: "SCMP_CMP_NE"},
		}})
	}
	if _, ok := target.name.Number("getpgid"); ok {
		generated = append(generated, generatedGroup{
			key: "getpgid-self",
			conditions: []generatedCondition{{
				name: "getpgid",
				args: []arg{{Index: 0, Value: 0, Op: "SCMP_CMP_EQ"}},
			}},
		})
	}
	// Moby already allows some of the calls required by the init process.
initCalls:
	for _, name := range []string{"clone", "clone3", "kill", "unshare"} {
		for _, g := range generated {
			if contains(g.names, name) {
				continue initCalls
			}
		}
		if _, ok := target.name.Number(name); ok {
			generated = append(generated, generatedGroup{key: "init-" + name, names: []string{name}})
		}
	}
	return generated
}

func commonGroup(key string, policies map[seccomp.Arch][]generatedGroup) (generatedGroup, bool) {
	var common generatedGroup
	first := true
	for _, target := range targetArchitectures {
		group, ok := findGroup(policies[target.name], key)
		if !ok {
			return generatedGroup{}, false
		}
		if first {
			common = group
			first = false
			continue
		}
		if len(common.args) > 0 || len(group.args) > 0 || len(common.conditions) > 0 || len(group.conditions) > 0 {
			if !sameArgGroup(common, group) {
				return generatedGroup{}, false
			}
			continue
		}
		common.names = intersect(common.names, group.names)
	}
	if len(common.args) == 0 && len(common.names) == 0 && len(common.conditions) == 0 {
		return generatedGroup{}, false
	}
	return common, true
}

func commonGroups(order []string, base map[string]generatedGroup) []generatedGroup {
	groups := make([]generatedGroup, 0, len(base))
	for _, key := range order {
		if group, ok := base[key]; ok {
			groups = append(groups, group)
		}
	}
	return groups
}

func additionalGroups(order []string, groups []generatedGroup, base map[string]generatedGroup) []generatedGroup {
	byKey := make(map[string]generatedGroup, len(groups))
	for _, group := range groups {
		byKey[group.key] = group
	}
	additional := make([]generatedGroup, 0, len(groups))
	for _, key := range order {
		group, ok := byKey[key]
		if !ok {
			continue
		}
		common, isCommon := base[key]
		if !isCommon || len(group.args) > 0 || len(group.conditions) > 0 {
			if !isCommon || !sameArgGroup(group, common) {
				additional = append(additional, group)
			}
			continue
		}
		group.names = difference(group.names, common.names)
		if len(group.names) > 0 {
			additional = append(additional, group)
		}
	}
	return additional
}

// Only allow groups reach this writer. Emit conditional matches before
// long name lists, preserving order within each kind. The caller emits
// errno exceptions first and keeps base and ABI sections separate.
func writePolicyGroups(w io.Writer, groups []generatedGroup, indent string) {
	for _, group := range groups {
		if group.key == "restricted-ioctl" {
			fmt.Fprintf(w, "%s# 32-bit ioctl allowlist: TCGETS, TCGETS2, TIOCSCTTY, TIOCGPGRP, TIOCGWINSZ, FIONREAD, FIONBIO, FIOCLEX.\n", indent)
		}
		if len(group.conditions) > 0 {
			writeConditions(w, group.conditions, indent)
		} else if len(group.args) > 0 {
			writeArgs(w, group.name, group.args, indent)
		}
	}
	for _, group := range groups {
		if len(group.names) > 0 {
			writeNames(w, group.names, indent)
		}
	}
}

func findGroup(groups []generatedGroup, key string) (generatedGroup, bool) {
	for _, group := range groups {
		if group.key == key {
			return group, true
		}
	}
	return generatedGroup{}, false
}

func sameArgGroup(a, b generatedGroup) bool {
	if len(a.conditions) > 0 || len(b.conditions) > 0 {
		if len(a.conditions) == 0 || len(a.conditions) != len(b.conditions) {
			return false
		}
		for i := range a.conditions {
			if a.conditions[i].name != b.conditions[i].name || len(a.conditions[i].args) != len(b.conditions[i].args) {
				return false
			}
			for j := range a.conditions[i].args {
				if a.conditions[i].args[j] != b.conditions[i].args[j] {
					return false
				}
			}
		}
		return true
	}
	if len(a.args) == 0 || len(a.args) != len(b.args) || a.name != b.name {
		return false
	}
	for i := range a.args {
		if a.args[i] != b.args[i] {
			return false
		}
	}
	return true
}

func intersect(a, b []string) []string {
	set := make(map[string]bool, len(b))
	for _, name := range b {
		set[name] = true
	}
	result := make([]string, 0, len(a))
	for _, name := range a {
		if set[name] {
			result = append(result, name)
		}
	}
	return result
}

func difference(a, b []string) []string {
	set := make(map[string]bool, len(b))
	for _, name := range b {
		set[name] = true
	}
	result := make([]string, 0, len(a))
	for _, name := range a {
		if !set[name] {
			result = append(result, name)
		}
	}
	return result
}

func withoutName(names []string, unwanted string) []string {
	result := make([]string, 0, len(names))
	for _, name := range names {
		if name != unwanted {
			result = append(result, name)
		}
	}
	return result
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func includeGroup(g group, target targetArchitecture) bool {
	if g.Includes != nil && len(g.Includes.Caps) > 0 {
		return false
	}
	if g.Excludes != nil && len(g.Excludes.Caps) > 0 && len(g.Args) == 0 {
		return false
	}
	if g.Includes != nil && len(g.Includes.Arches) > 0 {
		matched := false
		for _, name := range g.Includes.Arches {
			if target.mobyArches[name] {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if g.Excludes != nil {
		for _, name := range g.Excludes.Arches {
			if target.mobyArches[name] {
				return false
			}
		}
	}
	return true
}

func validNames(names []string, arch seccomp.Arch) []string {
	valid := make([]string, 0, len(names))
	for _, name := range names {
		if _, ok := arch.Number(name); ok && !deniedSyscalls[name] {
			valid = append(valid, name)
		}
	}
	return valid
}

func writeNames(w io.Writer, names []string, indent string) {
	fmt.Fprintf(w, "%s- names:\n", indent)
	for _, name := range names {
		fmt.Fprintf(w, "%s    - %s\n", indent, name)
	}
	fmt.Fprintf(w, "%s  action: allow\n", indent)
}

func writeArgs(w io.Writer, name string, args []arg, indent string) {
	writeConditions(w, []generatedCondition{{name: name, args: args}}, indent)
}

func writeConditions(w io.Writer, conditions []generatedCondition, indent string) {
	fmt.Fprintf(w, "%s- names_with_args:\n", indent)
	for _, condition := range conditions {
		fmt.Fprintf(w, "%s    - name: %s\n%s      arguments:\n", indent, condition.name, indent)
		for _, a := range condition.args {
			operation, ok := operations[a.Op]
			if !ok {
				fatal(fmt.Errorf("unsupported Moby comparison: %s", a.Op))
			}
			value := a.Value
			if a.Op == "SCMP_CMP_MASKED_EQ" {
				if a.ValueTwo == 0 {
					operation = "BitsNotSet"
				} else {
					value = a.ValueTwo
				}
			}
			fmt.Fprintf(w, "%s        - position: %d\n%s          operation: %s\n%s          value: %d\n", indent, a.Index, indent, operation, indent, value)
			if a.low32 {
				fmt.Fprintf(w, "%s          width: 32\n", indent)
			}
			if operation == "MaskedEqual" {
				fmt.Fprintf(w, "%s          mask: %d\n", indent, a.Value)
			}
		}
	}
	fmt.Fprintf(w, "%s  action: allow\n", indent)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
