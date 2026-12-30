package env

import (
	"fmt"
	"os"
	"syscall"

	seccompprofile "github.com/criyle/go-judge/seccomp"
	"github.com/elastic/go-seccomp-bpf"
	"github.com/elastic/go-seccomp-bpf/arch"
	"github.com/elastic/go-ucfg/yaml"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

type architectureSeccompConfig struct {
	DefaultAction seccomp.Action                       `config:"default_action" yaml:"default_action"`
	Base          architectureSeccompPolicy            `config:"base" yaml:"base"`
	Architectures map[string]architectureSeccompPolicy `config:"architectures" yaml:"architectures"`
}

type architectureSeccompPolicy struct {
	Syscalls []syscallGroupConfig `config:"syscalls" yaml:"syscalls"`
}

type syscallGroupConfig struct {
	seccomp.SyscallGroup `config:",inline" yaml:",inline"`
	Errno                *string `config:"errno" yaml:"errno"`
}

func (g syscallGroupConfig) compile() (seccomp.SyscallGroup, error) {
	group := g.SyscallGroup
	if g.Errno == nil {
		// Elastic defaults a plain errno action to EPERM.
		return group, nil
	}
	if group.Action != seccomp.ActionErrno {
		return group, fmt.Errorf("errno requires action: errno")
	}
	// Resolve canonical names on the target architecture. Linux reserves
	// error numbers 1..4095. Only the low data bits of the action change.
	for n := syscall.Errno(1); n <= 4095; n++ {
		if name := unix.ErrnoName(n); name != "" && name == *g.Errno {
			group.Action |= seccomp.Action(n)
			return group, nil
		}
	}
	return group, fmt.Errorf("unknown errno %q", *g.Errno)
}

func readSeccompConf(name string) ([]syscall.SockFilter, error) {
	var input []byte
	if name == "" {
		input = seccompprofile.DefaultProfile
	} else {
		var err error
		input, err = os.ReadFile(name)
		if err != nil {
			return nil, err
		}
	}
	conf, err := yaml.NewConfig(input)
	if err != nil {
		return nil, err
	}

	var config architectureSeccompConfig
	if err := conf.Unpack(&config); err != nil {
		return nil, err
	}
	info, err := arch.GetInfo("")
	if err != nil {
		return nil, fmt.Errorf("seccomp architecture: %w", err)
	}
	selected, ok := config.Architectures[info.Name]
	if !ok {
		return nil, fmt.Errorf("seccomp profile has no configuration for architecture %q", info.Name)
	}
	policy := seccomp.Policy{DefaultAction: config.DefaultAction}
	for i, rule := range append(config.Base.Syscalls, selected.Syscalls...) {
		group, err := rule.compile()
		if err != nil {
			return nil, fmt.Errorf("seccomp syscall group %d: %w", i, err)
		}
		policy.Syscalls = append(policy.Syscalls, group)
	}
	inst, err := policy.Assemble()
	if err != nil {
		return nil, err
	}
	rawInst, err := bpf.Assemble(inst)
	if err != nil {
		return nil, err
	}
	return toSockFilter(rawInst), nil
}

func toSockFilter(raw []bpf.RawInstruction) []syscall.SockFilter {
	filter := make([]syscall.SockFilter, 0, len(raw))
	for _, instruction := range raw {
		filter = append(filter, syscall.SockFilter{
			Code: instruction.Op,
			Jt:   instruction.Jt,
			Jf:   instruction.Jf,
			K:    instruction.K,
		})
	}
	return filter
}
