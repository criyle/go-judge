# go-judge

[![Go Reference](https://pkg.go.dev/badge/github.com/criyle/go-judge.svg)](https://pkg.go.dev/github.com/criyle/go-judge) [![Go Report Card](https://goreportcard.com/badge/github.com/criyle/go-judge)](https://goreportcard.com/report/github.com/criyle/go-judge) [![Release](https://img.shields.io/github/v/tag/criyle/go-judge)](https://github.com/criyle/go-judge/releases/latest) ![Build](https://github.com/criyle/go-judge/workflows/Build/badge.svg)

[中文文档](README.cn.md) | [Documentation](https://docs.goj.ac)

Fast, Simple, Secure

## Quick Start

### Install & Run

Download compiled executable `go-judge` for your platform from [Release](https://github.com/criyle/go-judge/releases) and run.

You can also run go-judge with Docker.

```bash
docker run -it --rm --privileged --shm-size=256m -p 127.0.0.1:5050:5050 --name=go-judge criyle/go-judge
```

This example publishes the port on the host loopback address. The `--privileged` flag enables nested sandboxes and grants broad host privileges. For remote access, restrict client addresses, enable `-auth-token` and use an encrypted connection.

### REST API

A REST service to run program in restricted environment (Listening on `localhost:5050` by default).

- **POST /run execute program in the restricted environment**
- GET /file list all cached file id to original name map
  - POST /file prepare a file in the go judge (in memory), returns fileId (can be referenced in /run parameter)
  - GET /file/:fileId downloads file from go judge (in memory), returns file content
  - DELETE /file/:fileId  delete file specified by fileId
- /ws WebSocket version for /run
- /stream WebSocket for stream run. Supports streaming interface
- GET /version gets build git version (e.g. `v1.9.0`) together with runtime information (go version, os, platform)
  - GET /config gets some configuration (e.g. `fileStorePath`, `runnerConfig`) together with some supported features

### REST API Interface

[API Interface Structure Definition](https://docs.goj.ac/api#rest-api-interface)

### Example Request & Response

[Example Request & Response](https://docs.goj.ac/example)

When go-judge applies a memory cgroup limit, it also disables swap for that cgroup when the kernel exposes swap accounting. If swap accounting is unavailable, go-judge warns during startup and leaves swap unrestricted; with `-no-fallback`, startup fails instead. The rlimit/rusage fallback cannot enforce this policy.

## Documentation

### Prerequisite

- Linux Kernel Version >= 3.10
- Cgroup file system mounted at /sys/fs/cgroup. Usually done by systemd

### Architecture

```text
+----------------------------------------------------------------------------------+
| Transport Layer (HTTP / WebSocket / FFI / ...)                                   |
+----------------------------------------------------------------------------------+
| Sandbox Worker (Environment Pool w/ Environment Builder )                        |
+-----------------------------------------------------------+----------------------+
| EnvExec                                                   | File Store           |
+--------------------+----------------+---------------------+---------------+------+
| Linux (go-sandbox) | Windows (winc) | macOS (app sandbox) | Shared Memory | Disk |
+--------------------+----------------+---------------------+---------------+------+
```

### Configurations

Command-line flags override non-empty `ES_*` environment variables, which override defaults. For example, `-http-addr` overrides `ES_HTTP_ADDR`. Run `go-judge --help` to list all flags and environment variable names.

When go-judge runs as PID 1, the HTTP, gRPC and monitoring addresses default to `:5050`, `:5051` and `:5052`, and `-release` defaults to true. The gRPC and monitoring endpoints still require explicit activation.

Server:

- Set the HTTP, gRPC and monitoring addresses with `-http-addr`, `-grpc-addr` and `-monitor-addr`. When the process ID is not 1, these default to `localhost:5050`, `localhost:5051` and `localhost:5052`.
- `-enable-grpc` enables the gRPC server. `-grpc-msg-size` sets the gRPC message size limit (default 64 MiB).
- `-auth-token` enables bearer authentication for REST and gRPC. Authentication is disabled by default.
- `-silent` disables logging. `-release` enables production logging.
- `-enable-debug` exposes `/debug/pprof/` and `-enable-metrics` exposes Prometheus metrics at `/metrics`. The monitoring server starts when either flag is enabled. Outside release mode, `-enable-debug` also enables debug logging.
- `-version` prints the version and exits.

Sandbox:

- Parallelism defaults to the CPU count. Set `-parallelism` to a positive integer. If you specify `-cpuset`, the number of CPU sets determines parallelism and `-parallelism` is ignored.
- `-mount-conf` specifies detailed mount configuration, please refer [File System Mount](https://docs.goj.ac/mount) as a reference (Linux only)
- `-file-timeout` is disabled by default. With `-file-timeout 30m`, the next cleanup after 30 minutes of inactivity removes the cached file. Reading or registering the file again restarts the timer.
- The default file store is in memory(`/dev/shm/`), local cache can be specified with `-dir` flag.
- `-output-limit` specifies size limit of POSIX rlimit of output (default 256MiB)
- `-copy-out-limit` specifies the default file copy out max (default 256MiB)

You can find [more available configuration here](https://docs.goj.ac/configuration).

### Run Terminal in the Container

Download `go-judge-shell` from [Release](https://github.com/criyle/go-judge/releases) and run. It will connect local `go-judge`, and open an interactive shell in the container for debugging purpose.

### Interaction idle limit

A `/run` request with at least two commands and a pipe mapping can set a top-level `"idleLimit": 2000000000` (two seconds in nanoseconds). Zero or omission disables the check.

The server checks for idleness only when it can observe both CPU usage and pipe activity. On unsupported backends, including Windows and macOS, valid requests still run with their usual CPU, wall-clock and pipe transfer limits. Clients need no capability check or retry. Invalid parameters are rejected on every backend.

Linux inotify observes traffic on the original direct or proxied pipes without holding either endpoint open. The group is idle when all commands are still running, no pipe makes progress for the idle limit, and each command uses less CPU time than 1% of its observed interval (minimum threshold of 1 ms). Commands killed by the resulting group cancellation report `Idleness Limit Exceeded`. The result does not assign blame to either endpoint.

When cgroup v2 `cpu.pressure` is available, idle time excludes time spent waiting for CPU by runnable tasks. Without it, a CPU-starved program can appear idle. Background threads also count toward the CPU threshold and may keep a program active even when its main thread is blocked.

A positive `idleLimit` must be at least one CPU sampling interval (`-time-limit-checker-interval`, 100 ms by default or when set to zero). The first valid CPU sample for each command establishes its baseline. The limit measures the minimum continuous idle time **observed in common by all commands**. It does not start at process launch.

For example, with both intervals set to 100 ms, two blocked commands sampled at 100 and 200 ms can trigger ILE at 200 ms. If the second command samples 1 ms later, the observed windows overlap for only 99 ms at 201 ms. The next complete round can trigger ILE at 301 ms. A shorter wall-clock limit may fire first. Idle checks stop when any command exits.

### Return Status

- Accepted: Program exited with status code 0 within time & memory limits
- Memory Limit Exceeded: Program uses more memory than memory limits
- Time Limit Exceeded: (`exitStatus` usually have value `9` as killed by `SIGKILL` after timeout)
  - Program uses more CPU time than cpuLimit
  - Or, program uses more clock time than clockLimit
- Output Limit Exceeded:
  - Program output more than pipeCollector limits
  - Or, program output more than output-limit
  - A command exceeded `transferLimit` on an outgoing pipe.
- File Error:
  - CopyIn file is not existed
  - Or, CopyIn file too large for container file system
  - Or, CopyOut file is not existed after program exited
- Non Zero Exit Status: Program exited with non 0 status code within time & memory limits
- Signalled: Program exited with signal (e.g. `SIGSEGV`)
- Dangerous Syscall: The program attempted a syscall denied by seccomp. Linux uses the built-in filter by default.
- Group Cancelled: Another command exceeded a pipe transfer limit and caused this process to be terminated.
- Internal Error:
  - Program is not exist
  - Or, container create not successful (e.g. not privileged docker)
  - Or, other errors

### Container Root Filesystem

For linux platform, the default mounts points are bind mounting host's `/lib`, `/lib64`, `/usr`, `/bin`, `/etc/ld.so.cache`, `/etc/alternatives`, `/etc/fpc.cfg`, `/dev/null`, `/dev/urandom`, `/dev/random`, `/dev/zero`, `/dev/full` and mounts tmpfs at `/w`, `/tmp` and creates `/proc`.

To [customize mount points](https://docs.goj.ac/mount#customization), please look at example `mount.yaml` file.

If `mount.yaml` is not specified, the size of `tmpfs` for `/w` and `/tmp` is configured through `-tmp-fs-param` with default value `size=128m,nr_inodes=4k`

If a file named `/.env` exists in the container rootfs, the container will load the file as environment variable line by line.

If a bind mount is specifying a target within the previous mounted one, please ensure the target exists in the previous mount point.

### Metrics Monitoring Endpoint

[Prometheus Metrics Monitoring Endpoint](https://docs.goj.ac/api#prometheus-monitor-api)

### Notice

> [!WARNING]  
> Windows and macOS support are experimental and should not be used in production environments

#### cgroup usage

For cgroup v1, the `go-judge` need root privilege to create `cgroup`. Either creates sub-directory `/sys/fs/cgroup/cpuacct/gojudge`, `/sys/fs/cgroup/memory/gojudge`, `/sys/fs/cgroup/pids/gojudge` and make execution user readable or use `sudo` to run it.

For cgroup v2, systemd dbus will be used to create a transient scope for cgroup integration.

If no permission to create cgroup, the cgroup related limit will not be effective.

#### cgroup v2 support

The cgroup v2 is supported by `go-judge` now when running as root since more Linux distribution are enabling cgroup v2 by default (e.g. Ubuntu 21.10+, Fedora 31+). However, for kernel < 5.19, due to missing `memory.max_usage_in_bytes` in `memory` controller, the memory usage is now accounted by `maxrss` returned by `wait4` syscall. Thus, the memory usage appears higher than those who uses cgroup v1. For kernel >= 5.19, `memory.peak` is being used.

When running in containers, the `go-judge` will migrate all processed into `/api` hierarchy to enable nesting support.

When running in Linux distributions powered by `systemd`, the `go-judge` will contact `systemd` via `dbus` to create a transient scope as cgroup root.

When running with kernel >= 5.7, the `go-judge` will try faster `clone3(CLONE_INTO_CGROUP)` and `vfork` method.

#### Memory Usage

`go-judge` relies on the Go runtime to collect garbage and return unused memory to the operating system. After a burst of requests, the process's resident memory (RSS) may take several minutes to drop.

To set a soft limit on memory managed by the Go runtime in the controller, use the [`GOMEMLIMIT`](https://go.dev/doc/gc-guide#Memory_limit) environment variable. RSS can exceed this limit. Size the controller's budget for the expected concurrency and input and output sizes. Allow additional memory for sandbox processes, memory-mapped files, and temporary filesystems, including the default Linux file cache in `/dev/shm`.
