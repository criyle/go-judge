package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/criyle/go-judge/envexec"
)

// Config defines go judge server configuration
type Config struct {
	// container
	ContainerInitPath  string
	PreFork            int
	TmpFsParam         string
	NetShare           bool
	MountConf          string
	SeccompConf        string
	NoSeccomp          bool
	Parallelism        int
	CgroupPrefix       string
	ContainerCredStart int
	NoFallback         bool

	// file store
	SrcPrefix []string
	Dir       string

	// runner limit
	TimeLimitCheckerInterval time.Duration
	ExtraMemoryLimit         *envexec.Size
	OutputLimit              *envexec.Size
	CopyOutLimit             *envexec.Size
	OpenFileLimit            int
	Cpuset                   []string
	EnableCPURate            bool
	CPUCfsPeriod             time.Duration
	FileTimeout              time.Duration

	// server config
	HTTPAddr      string
	EnableGRPC    bool
	GRPCAddr      string
	MonitorAddr   string
	AuthToken     string
	GRPCMsgSize   *envexec.Size
	EnableDebug   bool
	EnableMetrics bool

	// logger config
	Release bool
	Silent  bool

	// show version and exit
	Version bool
}

// Load applies defaults, then non-empty ES_* variables, then command-line flags.
func (c *Config) Load() error {
	return c.parse(c.flags(os.Getpid() == 1, os.Stdout), os.Args[1:], os.Getenv)
}

func envName(name string) string {
	return "ES_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

func (c *Config) parse(f *flag.FlagSet, args []string, getenv func(string) string) error {
	// Register all defaults before applying the environment so values such as
	// ES_AUTH_TOKEN never become defaults in help or error output.
	var envErr error
	f.VisitAll(func(opt *flag.Flag) {
		if envErr != nil {
			return
		}
		key := envName(opt.Name)
		if v := getenv(key); v != "" {
			if err := opt.Value.Set(v); err != nil {
				envErr = fmt.Errorf("%s: %w", key, err)
			}
		}
	})
	if envErr != nil {
		return envErr
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	// Explicit CPU sets determine the worker count when configured.
	if len(c.Cpuset) == 0 && c.Parallelism <= 0 {
		return errors.New("parallelism must be positive when cpuset is not set")
	}
	if c.TimeLimitCheckerInterval < 0 {
		return errors.New("time-limit-checker-interval must not be negative")
	}
	return nil
}

func (c *Config) flags(pid1 bool, stdout io.Writer) *flag.FlagSet {
	host := "localhost"
	if pid1 {
		c.Release = true
		host = ""
	}
	if c.Parallelism <= 0 {
		c.Parallelism = runtime.NumCPU()
	}

	f := flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	usage := f.Usage
	f.Usage = func() {
		usage()
		fmt.Fprintln(f.Output(), "\nGenerated environment variables:")
		f.VisitAll(func(opt *flag.Flag) { fmt.Fprintln(stdout, "  ", envName(opt.Name)) })
	}

	// Keep integer flags decimal, including values with leading zeros.
	integer := func(p *int, name string, val int, usage string) {
		*p = val
		f.Func(name, usage, func(s string) error {
			v, err := strconv.Atoi(s)
			if err == nil {
				*p = v
			}
			return err
		})
		f.Lookup(name).DefValue = strconv.Itoa(val)
	}
	list := func(p *[]string, name, usage string) {
		f.Func(name, usage, func(s string) error {
			*p = strings.Split(s, ",")
			return nil
		})
	}
	size := func(p **envexec.Size, name string, val envexec.Size, usage string) {
		*p = &val
		f.Var(*p, name, usage)
	}

	f.StringVar(&c.ContainerInitPath, "container-init-path", c.ContainerInitPath, "container init path")
	integer(&c.PreFork, "pre-fork", 1, "number of workers to prefork")
	f.StringVar(&c.TmpFsParam, "tmp-fs-param", "size=128m,nr_inodes=4k", "tmpfs mount data (only for default mount with no mount.yaml)")
	f.BoolVar(&c.NetShare, "net-share", c.NetShare, "share net namespace with host")
	f.StringVar(&c.MountConf, "mount-conf", "mount.yaml", "specifies mount configuration file")
	f.StringVar(&c.SeccompConf, "seccomp-conf", c.SeccompConf, "specifies seccomp filter override (default: embedded Moby profile)")
	f.BoolVar(&c.NoSeccomp, "no-seccomp", c.NoSeccomp, "force-disable seccomp for troubleshooting and benchmarking")
	integer(&c.Parallelism, "parallelism", c.Parallelism, "maximum number of concurrent executions")
	f.StringVar(&c.CgroupPrefix, "cgroup-prefix", "gojudge", "control cgroup prefix")
	integer(&c.ContainerCredStart, "container-cred-start", 0, "control the start uid&gid for container (0 uses unprivileged root)")
	f.BoolVar(&c.NoFallback, "no-fallback", c.NoFallback, "exit if fallback to rlimit / rusage mode")

	list(&c.SrcPrefix, "src-prefix", "comma-separated source directory prefixes for copyIn")
	f.StringVar(&c.Dir, "dir", c.Dir, "specifies directory to store file upload / download (in memory by default)")

	f.DurationVar(&c.TimeLimitCheckerInterval, "time-limit-checker-interval", 100*time.Millisecond, "specifies time limit checker interval")
	size(&c.ExtraMemoryLimit, "extra-memory-limit", 16<<10, "specifies extra memory buffer for check memory limit")
	size(&c.OutputLimit, "output-limit", 256<<20, "specifies POSIX rlimit for output for each command")
	size(&c.CopyOutLimit, "copy-out-limit", 256<<20, "specifies default file copy out max")
	integer(&c.OpenFileLimit, "open-file-limit", 256, "specifies max open file count")
	list(&c.Cpuset, "cpuset", "comma-separated CPU sets for containers")
	f.BoolVar(&c.EnableCPURate, "enable-cpu-rate", c.EnableCPURate, "enable cpu cgroup rate control")
	f.DurationVar(&c.CPUCfsPeriod, "cpu-cfs-period", 100*time.Millisecond, "set cpu.cfs_period")
	f.DurationVar(&c.FileTimeout, "file-timeout", c.FileTimeout, "file store entry lifetime")

	f.StringVar(&c.HTTPAddr, "http-addr", host+":5050", "HTTP listen address")
	f.BoolVar(&c.EnableGRPC, "enable-grpc", c.EnableGRPC, "enable gRPC endpoint")
	f.StringVar(&c.GRPCAddr, "grpc-addr", host+":5051", "gRPC listen address")
	f.StringVar(&c.MonitorAddr, "monitor-addr", host+":5052", "metrics and debug listen address")
	f.Func("auth-token", "bearer token for REST and gRPC", func(token string) error {
		c.AuthToken = token
		return nil
	})
	size(&c.GRPCMsgSize, "grpc-msg-size", 64<<20, "message size limit for gRPC message")
	f.BoolVar(&c.EnableDebug, "enable-debug", c.EnableDebug, "enable debug endpoint")
	f.BoolVar(&c.EnableMetrics, "enable-metrics", c.EnableMetrics, "enable Prometheus metrics endpoint")

	f.BoolVar(&c.Release, "release", c.Release, "enable release logging")
	f.BoolVar(&c.Silent, "silent", c.Silent, "do not print logs")
	f.BoolVar(&c.Version, "version", c.Version, "show version and exit")

	return f
}
