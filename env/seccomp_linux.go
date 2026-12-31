package env

import (
	"fmt"
	"os"
	"strings"
	"syscall"

	seccompprofile "github.com/criyle/go-judge/seccomp"
	"github.com/criyle/go-seccomp"
	"go.yaml.in/yaml/v3"
	"golang.org/x/sys/unix"
)

type architectureSeccompConfig struct {
	DefaultAction string                                     `yaml:"default_action"`
	Base          architectureSeccompPolicy                  `yaml:"base"`
	Architectures map[seccomp.Arch]architectureSeccompPolicy `yaml:"architectures"`
}

type architectureSeccompPolicy struct {
	Syscalls []syscallGroupConfig `yaml:"syscalls"`
}

type syscallGroupConfig struct {
	Names  []string            `yaml:"names"`
	Rules  []syscallRuleConfig `yaml:"names_with_args"`
	Action string              `yaml:"action"`
	Errno  yaml.Node           `yaml:"errno"`
}

type syscallRuleConfig struct {
	Name      string                  `yaml:"name"`
	Arguments []syscallArgumentConfig `yaml:"arguments"`
}

type syscallArgumentConfig struct {
	Position  yaml.Node `yaml:"position"`
	Argument  yaml.Node `yaml:"argument"`
	Width     yaml.Node `yaml:"width"`
	Operation string    `yaml:"operation"`
	Value     yaml.Node `yaml:"value"`
	Mask      yaml.Node `yaml:"mask"`
}

func (a *syscallArgumentConfig) condition() (seccomp.Condition, error) {
	var c seccomp.Condition
	op, ok := seccompComparisons[strings.ToLower(a.Operation)]
	if !ok {
		return c, fmt.Errorf("invalid comparison %q", a.Operation)
	}
	c.Op = op
	hasMask := !a.Mask.IsZero()
	if (op == seccomp.MaskedEqual) != hasMask {
		return c, fmt.Errorf("mask must be specified exactly for MaskedEqual")
	}
	index, field := &a.Position, "position"
	if !a.Argument.IsZero() {
		index, field = &a.Argument, "argument"
	}
	i, err := unsignedField(index, field, 32)
	if err != nil {
		return c, err
	}
	if i > 5 {
		return c, fmt.Errorf("invalid argument index %d", i)
	}
	c.Index = uint32(i)
	bits := 64
	if !a.Width.IsZero() {
		width, err := unsignedField(&a.Width, "width", 64)
		if err != nil {
			return c, err
		}
		if width != 32 && width != 64 {
			return c, fmt.Errorf("line %d: width must be 32 or 64", a.Width.Line)
		}
		bits = int(width)
	}
	c.Low32 = bits == 32
	if c.Value, err = unsignedField(&a.Value, "value", bits); err != nil {
		return c, err
	}
	c.Mask, err = unsignedField(&a.Mask, "mask", bits)
	return c, err
}

func seccompAction(name string, errno yaml.Node) (seccomp.Action, error) {
	name = strings.ToLower(name)
	if errno.Kind == yaml.AliasNode {
		errno = *errno.Alias
	}
	if !errno.IsZero() && (errno.Kind != yaml.ScalarNode || errno.ShortTag() != "!!str") {
		return seccomp.Action{}, fmt.Errorf("errno must be a symbolic name")
	}
	if !errno.IsZero() && name != "errno" {
		return seccomp.Action{}, fmt.Errorf("errno requires action: errno")
	}
	switch name {
	case "allow":
		return seccomp.Allow(), nil
	case "kill_thread":
		return seccomp.KillThread(), nil
	case "kill_process":
		return seccomp.KillProcess(), nil
	case "trace":
		return seccomp.Trace(0), nil
	case "trap":
		return seccomp.Trap(), nil
	case "log":
		return seccomp.Log(), nil
	case "errno":
		if errno.IsZero() {
			return seccomp.Errno(syscall.EPERM), nil
		}
		for n := syscall.Errno(1); n <= 4095; n++ {
			if canonical := unix.ErrnoName(n); canonical != "" && canonical == errno.Value {
				return seccomp.Errno(n), nil
			}
		}
		return seccomp.Action{}, fmt.Errorf("unknown errno %q", errno.Value)
	default:
		return seccomp.Action{}, fmt.Errorf("invalid seccomp action %q", name)
	}
}

var seccompComparisons = map[string]seccomp.Op{
	"equal": seccomp.Equal, "notequal": seccomp.NotEqual,
	"lessthan": seccomp.LessThan, "lessorequal": seccomp.LessOrEqual,
	"greaterthan": seccomp.GreaterThan, "greaterorequal": seccomp.GreaterOrEqual,
	"bitsset": seccomp.BitsSet, "bitsnotset": seccomp.BitsNotSet,
	"maskedequal": seccomp.MaskedEqual,
}

// Earlier generated profiles included 32-bit time64 entry points in the
// arm64 allow list. They have no native arm64 syscall. Only omit these
// obsolete unconditional allows, never a restriction or an arbitrary typo.
func legacyARM64Allow(name string) bool {
	switch name {
	case "clock_adjtime64", "clock_getres_time64", "clock_gettime64", "clock_nanosleep_time64",
		"futex_time64", "io_pgetevents_time64", "mq_timedreceive_time64", "mq_timedsend_time64",
		"ppoll_time64", "pselect6_time64", "recvmmsg_time64", "rt_sigtimedwait_time64",
		"sched_rr_get_interval_time64", "semtimedop_time64", "timer_gettime64", "timer_settime64",
		"timerfd_gettime64", "timerfd_settime64", "utimensat_time64":
		return true
	}
	return false
}

func (g syscallGroupConfig) compile(arch seccomp.Arch) (seccomp.Group, error) {
	action, err := seccompAction(g.Action, g.Errno)
	if err != nil {
		return seccomp.Group{}, err
	}
	group := seccomp.Group{Action: action}
	seen := make(map[uint32]bool, len(g.Names))
	for _, name := range g.Names {
		nr, ok := arch.Number(name)
		if !ok {
			if arch == seccomp.ARM64 && action == seccomp.Allow() && legacyARM64Allow(name) {
				continue
			}
			return seccomp.Group{}, fmt.Errorf("unknown %s syscall %q", arch, name)
		}
		if seen[nr] {
			return seccomp.Group{}, fmt.Errorf("duplicate syscall %q", name)
		}
		seen[nr] = true
		group.Names = append(group.Names, name)
	}
	for _, r := range g.Rules {
		rule := seccomp.Rule{Name: r.Name}
		for _, arg := range r.Arguments {
			c, err := arg.condition()
			if err != nil {
				return seccomp.Group{}, fmt.Errorf("%s: %w", r.Name, err)
			}
			rule.All = append(rule.All, c)
		}
		group.Rules = append(group.Rules, rule)
	}
	return group, nil
}

type seccompFilters struct {
	base, workload []syscall.SockFilter
}

func readSeccompConf(name string) (*seccompFilters, error) {
	input := seccompprofile.DefaultProfile
	if name != "" {
		var err error
		input, err = os.ReadFile(name)
		if err != nil {
			return nil, err
		}
	}
	arch, err := seccomp.Native()
	if err != nil {
		return nil, err
	}
	return compileSeccomp(input, arch)
}

func compileSeccomp(input []byte, arch seccomp.Arch) (*seccompFilters, error) {
	var config struct {
		Init     architectureSeccompConfig `yaml:",inline"`
		Workload yaml.Node                 `yaml:"workload"`
	}
	if err := decodeConfig(input, &config); err != nil {
		return nil, err
	}
	var spelling argumentSpelling
	base, err := config.Init.compile(arch, &spelling)
	if err != nil {
		return nil, err
	}
	filters := &seccompFilters{base: base}
	if config.Workload.IsZero() {
		return filters, nil
	}
	if config.Workload.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("workload must be a seccomp policy mapping")
	}
	// Decode with KnownFields, which yaml.Node.Decode does not enforce.
	data, err := yaml.Marshal(&config.Workload)
	if err != nil {
		return nil, fmt.Errorf("workload: %w", err)
	}
	var workload architectureSeccompConfig
	if err = decodeConfig(data, &workload); err != nil {
		return nil, fmt.Errorf("workload: %w", err)
	}
	if workload.Architectures == nil {
		workload.Architectures = map[seccomp.Arch]architectureSeccompPolicy{arch: {}}
	}
	filters.workload, err = workload.compile(arch, &spelling)
	if err != nil {
		return nil, fmt.Errorf("workload: %w", err)
	}
	return filters, nil
}

type argumentSpelling struct{ position, argument bool }

func (config architectureSeccompConfig) compile(arch seccomp.Arch, spelling *argumentSpelling) ([]syscall.SockFilter, error) {
	selected, ok := config.Architectures[arch]
	if !ok {
		return nil, fmt.Errorf("seccomp profile has no configuration for architecture %q", arch)
	}
	// The legacy argument spelling is supported, but cannot be mixed with
	// position anywhere in the same profile, even in unselected sections.
	check := func(section architectureSeccompPolicy, selected bool) error {
		for _, g := range section.Syscalls {
			if !selected {
				if _, err := seccompAction(g.Action, g.Errno); err != nil {
					return err
				}
			}
			for _, r := range g.Rules {
				for _, arg := range r.Arguments {
					spelling.position = spelling.position || !arg.Position.IsZero()
					spelling.argument = spelling.argument || !arg.Argument.IsZero()
					if !selected {
						if _, err := arg.condition(); err != nil {
							return fmt.Errorf("%s: %w", r.Name, err)
						}
					}
				}
			}
		}
		return nil
	}
	if err := check(config.Base, true); err != nil {
		return nil, err
	}
	for key, section := range config.Architectures {
		if err := check(section, key == arch); err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
	}
	if spelling.position && spelling.argument {
		return nil, fmt.Errorf("seccomp profile mixes position and argument fields")
	}
	fallback, err := seccompAction(config.DefaultAction, yaml.Node{})
	if err != nil {
		return nil, fmt.Errorf("default_action: %w", err)
	}
	policy := seccomp.Policy{Default: fallback}
	for i, g := range append(config.Base.Syscalls, selected.Syscalls...) {
		group, err := g.compile(arch)
		if err != nil {
			return nil, fmt.Errorf("seccomp syscall group %d: %w", i, err)
		}
		// A legacy arm64 allow group can consist entirely of obsolete
		// time64 names. Still reject genuinely empty input groups.
		if len(g.Names) > 0 && len(group.Names) == 0 && len(group.Rules) == 0 {
			continue
		}
		policy.Groups = append(policy.Groups, group)
	}
	if len(policy.Groups) == 0 {
		return nil, fmt.Errorf("seccomp profile has no syscall groups")
	}
	return policy.CompileFor(arch)
}
