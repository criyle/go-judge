package config

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, pid1 bool, env map[string]string, args ...string) Config {
	t.Helper()
	var c Config
	f := c.flags(pid1, io.Discard)
	f.SetOutput(io.Discard)
	if err := c.parse(f, args, func(key string) string { return env[key] }); err != nil {
		t.Fatal(err)
	}
	return c
}

func check(t *testing.T, name string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func TestDefaults(t *testing.T) {
	c := load(t, false, nil)
	check(t, "http-addr", c.HTTPAddr, "localhost:5050")
	check(t, "grpc-addr", c.GRPCAddr, "localhost:5051")
	check(t, "monitor-addr", c.MonitorAddr, "localhost:5052")
	check(t, "release", c.Release, false)
	check(t, "parallelism", c.Parallelism, runtime.NumCPU())
	check(t, "pre-fork", c.PreFork, 1)
	check(t, "mount-conf", c.MountConf, "mount.yaml")
	check(t, "cgroup-prefix", c.CgroupPrefix, "gojudge")
	check(t, "tmp-fs-param", c.TmpFsParam, "size=128m,nr_inodes=4k")
	check(t, "time-limit-checker-interval", c.TimeLimitCheckerInterval, 100*time.Millisecond)
	check(t, "cpu-cfs-period", c.CPUCfsPeriod, 100*time.Millisecond)
	check(t, "open-file-limit", c.OpenFileLimit, 256)
	check(t, "output-limit", c.OutputLimit.Byte(), uint64(256<<20))
	check(t, "copy-out-limit", c.CopyOutLimit.Byte(), uint64(256<<20))
	check(t, "extra-memory-limit", c.ExtraMemoryLimit.Byte(), uint64(16<<10))
	check(t, "grpc-msg-size", c.GRPCMsgSize.Byte(), uint64(64<<20))

	c = load(t, true, nil)
	check(t, "http-addr", c.HTTPAddr, ":5050")
	check(t, "grpc-addr", c.GRPCAddr, ":5051")
	check(t, "monitor-addr", c.MonitorAddr, ":5052")
	check(t, "release", c.Release, true)
}

func TestPrecedence(t *testing.T) {
	env := map[string]string{
		"ES_HTTP_ADDR":      ":8000",
		"ES_GRPC_ADDR":      "",
		"ES_RELEASE":        "false",
		"ES_AUTH_TOKEN":     "env-token",
		"ES_CPU_CFS_PERIOD": "40ms",
		"ES_GRPC_MSG_SIZE":  "32MB",
		"ES_SRC_PREFIX":     "/a,/b",
		"ES_PRE_FORK":       "08",
	}
	c := load(t, true, env)
	check(t, "http-addr", c.HTTPAddr, ":8000")
	check(t, "grpc-addr", c.GRPCAddr, ":5051")
	check(t, "release", c.Release, false)
	check(t, "auth-token", c.AuthToken, "env-token")
	check(t, "cpu-cfs-period", c.CPUCfsPeriod, 40*time.Millisecond)
	check(t, "grpc-msg-size", c.GRPCMsgSize.Byte(), uint64(32<<20))
	check(t, "src-prefix", c.SrcPrefix, []string{"/a", "/b"})
	check(t, "pre-fork", c.PreFork, 8)

	c = load(t, true, env, "-http-addr=test.example:80", "--release", "-auth-token", "test.token",
		"-cpu-cfs-period=1s", "-grpc-msg-size=128k", "-src-prefix=/c", "-src-prefix=/d,/e", "-pre-fork=09", "-cpuset=1,3")
	check(t, "http-addr", c.HTTPAddr, "test.example:80")
	check(t, "release", c.Release, true)
	check(t, "auth-token", c.AuthToken, "test.token")
	check(t, "cpu-cfs-period", c.CPUCfsPeriod, time.Second)
	check(t, "grpc-msg-size", c.GRPCMsgSize.Byte(), uint64(128<<10))
	check(t, "src-prefix", c.SrcPrefix, []string{"/d", "/e"})
	check(t, "pre-fork", c.PreFork, 9)
	check(t, "cpuset", c.Cpuset, []string{"1", "3"})
}

func TestInvalidEnvironment(t *testing.T) {
	for _, key := range []string{"ES_RELEASE", "ES_PARALLELISM", "ES_FILE_TIMEOUT", "ES_OUTPUT_LIMIT"} {
		var c Config
		err := c.parse(c.flags(false, io.Discard), []string{"-release=false"}, func(k string) string {
			if k == key {
				return "invalid"
			}
			return ""
		})
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("expected error naming %s, got %v", key, err)
		}
	}
}

func TestUsage(t *testing.T) {
	for _, arg := range []string{"--help", "-unknown", "-parallelism=bad"} {
		t.Run(arg, func(t *testing.T) {
			var output bytes.Buffer
			var c Config
			f := c.flags(false, &output)
			f.SetOutput(&output)
			err := c.parse(f, []string{arg}, func(key string) string {
				if key == "ES_AUTH_TOKEN" {
					return "secret-token"
				}
				return ""
			})
			if err == nil || errors.Is(err, flag.ErrHelp) != (arg == "--help") {
				t.Fatalf("unexpected error: %v", err)
			}
			if strings.Contains(output.String(), "secret-token") || strings.Contains(err.Error(), "secret-token") {
				t.Fatal("token leaked in usage or error")
			}
			for _, name := range []string{"-auth-token", "ES_AUTH_TOKEN", "ES_CPU_CFS_PERIOD", "ES_GRPC_MSG_SIZE", "ES_TMP_FS_PARAM"} {
				if !strings.Contains(output.String(), name) {
					t.Errorf("help missing %s", name)
				}
			}
		})
	}
}

func TestWorkerLimits(t *testing.T) {
	for _, tc := range []struct {
		args []string
		env  map[string]string
		want string
	}{
		{args: []string{"-parallelism=0"}, want: "parallelism"},
		{env: map[string]string{"ES_PARALLELISM": "-1"}, want: "parallelism"},
		{args: []string{"-time-limit-checker-interval=-1ms"}, want: "time-limit-checker-interval"},
		{env: map[string]string{"ES_TIME_LIMIT_CHECKER_INTERVAL": "-1s"}, want: "time-limit-checker-interval"},
	} {
		var c Config
		err := c.parse(c.flags(false, io.Discard), tc.args, func(k string) string { return tc.env[k] })
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("args=%v env=%v: expected error naming %s, got %v", tc.args, tc.env, tc.want, err)
		}
	}
	c := load(t, false, map[string]string{"ES_PARALLELISM": "0", "ES_TIME_LIMIT_CHECKER_INTERVAL": "-1s"}, "-parallelism=2", "-time-limit-checker-interval=0")
	check(t, "parallelism", c.Parallelism, 2)
	check(t, "interval", c.TimeLimitCheckerInterval, time.Duration(0))
	c = load(t, false, nil, "-parallelism=0", "-cpuset=0,1")
	check(t, "cpuset", c.Cpuset, []string{"0", "1"})
}
