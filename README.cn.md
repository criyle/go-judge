# go-judge

[![Go Reference](https://pkg.go.dev/badge/github.com/criyle/go-judge.svg)](https://pkg.go.dev/github.com/criyle/go-judge) [![Go Report Card](https://goreportcard.com/badge/github.com/criyle/go-judge)](https://goreportcard.com/report/github.com/criyle/go-judge) [![Release](https://img.shields.io/github/v/tag/criyle/go-judge)](https://github.com/criyle/go-judge/releases/latest) ![Build](https://github.com/criyle/go-judge/workflows/Build/badge.svg)

[English](README.md) | [文档](https://docs.goj.ac/cn)

快速，简单，安全

## 快速上手

### 安装和运行

下载对应平台预编译二进制文件 `go-judge` [Release](https://github.com/criyle/go-judge/releases) 并在终端开启

也可以使用 Docker 运行。

```bash
docker run -it --rm --privileged --shm-size=256m -p 127.0.0.1:5050:5050 --name=go-judge criyle/go-judge
```

此示例将端口发布到宿主机的回环地址。`--privileged` 用于嵌套沙箱，会授予容器较高的宿主机权限。如需远程访问，请限制来源地址，启用 `-auth-token` 鉴权并使用加密连接。

### REST API 接口

沙箱服务提供 REST API 接口来在受限制的环境中运行程序（默认监听于 `localhost:5050`）。

- **POST /run 在受限制的环境中运行程序**
- GET /file 得到所有在文件存储中的文件 ID 到原始命名映射
  - POST /file 上传一个文件到文件存储，返回一个文件 ID 用于提供给 /run 接口
  - GET /file/:fileId 下载文件 ID 指定的文件
  - DELETE /file/:fileId 删除文件 ID 指定的文件
- /ws /run 接口的 WebSocket 版
- /stream 运行交互式命令。支持流式 api
- /version 获取构建的 Git 版本 (例如 v1.9.0) 以及运行时信息 (go 版本, 操作系统, 平台)
  - /config 获取部分配置信息 (例如 fileStorePath, runnerConfig) 以及支持的功能特性

### REST API 接口定义

[接口数据类型定义](https://docs.goj.ac/cn/api#rest-api-接口定义)

### 示例

请使用 postman 或其他 REST API 调试工具向 http://localhost:5050/run 发送请求

[请求实例](https://docs.goj.ac/cn/example)

## 进阶设置

### 运行要求

- Linux 内核版本 >= 3.10
- 系统 Cgroup 文件系统挂载于 `/sys/fs/cgroup`（Systemd 默认）

### 系统架构

```text
+----------------------------------------------------------------------------+
| 传输层 (HTTP / WebSocket / FFI / ...)                                      |
+----------------------------------------------------------------------------+
| 工作协程 (运行环境池 和 运行环境生产者 )                                     |
+-----------------------------------------------------------+----------------+
| 运行环境                                                   | 文件存储       |
+--------------------+----------------+---------------------+----------+-----+
| Linux (go-sandbox) | Windows (winc) | macOS (app sandbox) | 共享内存 | 磁盘 |
+--------------------+----------------+---------------------+----------+-----+
```

### 配置

配置优先级从高到低为命令行参数、非空的 `ES_*` 环境变量、默认值。例如，`-http-addr` 会覆盖 `ES_HTTP_ADDR`。运行 `go-judge --help` 可查看全部参数和环境变量名。

当 go-judge 以 PID 1 运行时，HTTP、gRPC 和监控的默认监听地址分别为 `:5050`、`:5051` 和 `:5052`，并默认启用 `-release`。gRPC 和监控仍需显式开启。

服务相关:

- 使用 `-http-addr`、`-grpc-addr` 和 `-monitor-addr` 指定监听地址。进程 PID 不为 1 时，默认值分别为 `localhost:5050`、`localhost:5051` 和 `localhost:5052`。
- 使用 `-enable-grpc` 开启 gRPC 服务。`-grpc-msg-size` 指定 gRPC 消息大小限制（默认 64 MiB）。
- 使用 `-auth-token` 为 REST 和 gRPC 开启令牌鉴权。默认不启用鉴权。
- 使用 `-silent` 关闭日志，或使用 `-release` 启用生产环境日志格式。
- 使用 `-enable-debug` 开启 `/debug/pprof/`，使用 `-enable-metrics` 开启 Prometheus 的 `/metrics`。任意一项开启时，服务才会监听监控地址。`-enable-debug` 也会在非生产模式下启用调试日志。
- 使用 `-version` 打印版本并退出。

沙箱相关:

- 默认并行数为 CPU 数量。`-parallelism` 必须为正数。指定 `-cpuset` 时，并行数由 CPU 集合的数量决定，忽略 `-parallelism`。
- 使用 `-mount-conf` 指定沙箱文件系统挂载细节，详细请参见 [文件系统挂载](https://docs.goj.ac/cn/mount) (仅 Linux)
- `-file-timeout` 默认关闭。设为 `30m` 时，缓存文件在连续 30 分钟未被访问后，下一次定期清理时删除。读取或重新登记文件会重新计时。
- 默认文件存储在共享内存文件系统中（`/dev/shm/`），可以使用 `-dir` 指定另外的本地目录为文件存储
- 默认最大输出限制为 `256MiB`，使用 `-output-limit` 指定 POSIX rlimit 的输出限制
- 默认最大 `copyOut` 文件大小为 `256MiB` ，使用 `-copy-out-limit` 指定

可以[在此查看更多配置文档](https://docs.goj.ac/cn/configuration)。

### 指标监控

[Prometheus 指标监控接口](https://docs.goj.ac/cn/api#prometheus-监控接口)

### 在沙箱中运行终端

从 [Release](https://github.com/criyle/go-judge/releases) 下载 `go-judge-shell` 。运行将连接本地 `go-judge` 沙箱服务并开启一个容器内的终端用于调试。

### 交互空闲限制

可在 `/run` 请求顶层设置 `"idleLimit": 2000000000`（2 秒，单位为纳秒）。请求须包含至少两个命令及一条管道映射。省略或设为零时关闭。

服务端仅在能同时观测 CPU 用量和管道活动时判定空闲。Windows、macOS 等暂不支持的环境仍按原有 CPU、实际运行时间和管道传输量限制执行有效请求，客户端无需探测或重试。所有环境均拒绝非法参数。

启用后，通过 Linux inotify 监测原有直连或代理管道的读写，不额外持有管道端点。只有整组进程均存活、管道持续没有进展，且每个进程在整个空闲时段消耗的 CPU 时间均低于实际观测时长的 1%（阈值最小为 1 毫秒）时，才会触发空闲超限。此时取消整组，因取消而终止的进程返回 `Idleness Limit Exceeded`。该结果无法判定哪一方应负责。

如能读取 cgroup v2 的 `cpu.pressure`，空闲时长会扣除可运行线程等待 CPU 调度的时间。缺少此统计时，持续计算但分到的 CPU 时间过少的程序可能被判为空闲。后台线程的 CPU 消耗也计入阈值，即使主线程已阻塞，程序仍可能达到时间上限。

非零的 `idleLimit` 至少为一个 CPU 采样周期（`-time-limit-checker-interval`，默认或设为零时为 100 毫秒）。每个命令以首次有效的 CPU 采样为起点。只有**所有命令连续空闲的观测窗口重叠满指定时长**，才会触发 ILE。进程启动到首次采样之间的时间不计入空闲时长。

例如，采样周期和空闲时限均为 100 毫秒，两个命令从启动起就一直阻塞。如果两者都在第 100、200 毫秒采样，第 200 毫秒即可触发 ILE。如果第二个命令每次晚 1 毫秒采样，到第 201 毫秒时共同观测时长只有 99 毫秒，要等到下一轮收齐样本的第 301 毫秒才能触发 ILE。较短的实际运行时间限制可能先触发。任一命令退出后停止空闲检测。

### /run 接口返回状态

- Accepted: 程序在资源限制内正常退出
- Memory Limit Exceeded: 超出内存限制
- Time Limit Exceeded: （通常 `exitStatus` 为 `9`（超时时被 `SIGKILL` 结束））
  - 超出 `timeLimit` 时间限制
  - 或者超过 `clockLimit` 等待时间限制
- Output Limit Exceeded:
  - 超出 `pipeCollector` 限制
  - 或者超出 `-output-limit` 最大输出限制
  - 写入管道的数据超过该方向的 `transferLimit`
- File Error:
  - `copyIn` 指定文件不存在
  - 或者 `copyIn` 指定文件大小超出沙箱文件系统限制
  - 或者 `copyOut` 指定文件不存在
- Non Zero Exit Status: 程序用非 0 返回值退出
- Signalled: 程序收到结束信号而退出（例如 `SIGSEGV`）
- Dangerous Syscall: 程序调用了被 seccomp 过滤器拒绝的系统调用。Linux 默认启用内置过滤器。
- Group Cancelled: 同组其他进程的管道输出超限，导致本进程被终止。
- Internal Error:
  - 指定程序路径不存在
  - 或者容器创建失败（比如使用非特权 docker）
  - 或者其他错误

### 容器的文件系统

在 Linux 平台，默认只读挂载点包括主机的 `/lib`, `/lib64`, `/usr`, `/bin`, `/etc/ld.so.cache`, `/etc/alternatives`, `/etc/fpc.cfg`, `/dev/null`, `/dev/urandom`, `/dev/random`, `/dev/zero`, `/dev/full` 和临时文件系统 `/w`, `/tmp` 以及 `/proc`。

使用 `mount.yaml` [定制容器文件系统](https://docs.goj.ac/cn/mount#%E8%87%AA%E5%AE%9A%E4%B9%89%E6%8C%82%E8%BD%BD)。

不使用 `mount.yaml` 时，`/w` 的 `/tmp` 挂载 `tmpfs` 大小通过 `-tmp-fs-param` 指定，默认值为 `size=128m,nr_inodes=4k`

如果在容器的根目录存在 `/.env` 文件，那么这个文件会在容器创建时被载入。文件的每一行会作为环境变量的初始值加入到运行程序当中。

如果之后指定的挂载点目标在之前的挂载点之下，那么需要保证之前的挂载点存在目标文件或者文件夹。

### 注意

> [!WARNING]  
> Windows 和 macOS 平台为实验性支持，请不要在生产环境使用

#### 使用 cgroup

在 cgroup v1 系统上 `go-judge` 需要 `root` 权限创建 `cgroup`。请使用 `sudo` 以 `root` 用户运行或者确保运行用户拥有以下目录的读写权限 `/sys/fs/cgroup/cpuacct/gojudge`, `/sys/fs/cgroup/memory/gojudge`, `/sys/fs/cgroup/pids/gojudge`。

在 cgroup v2 系统上，`go-judge` 会和 `system dbus` 沟通，创建一个临时 `scope`。如果 `systemd` 不存在，并且拥有 `root` 权限那么将尝试进行嵌套初始化。

如果没有 `cgroup` 的权限，那么 `cgroup` 相关的资源配置将不会生效。

#### cgroup v2

`go-judge` 目前已经支持 cgroup v2 鉴于越来越多的 Linux 发行版默认启用 cgroup v2 而不是 v1 （比如 Ubuntu 21.10+，Fedora 31+）。然而，对于内核版本小于 5.19 的版本，因为 cgroup v2 在内存控制器里面缺少 `memory.max_usage_in_bytes`，内存使用量计数会转而采用 `maxrss` 指标。这项指标会显示的比使用 cgroup v1 时候要稍多，在运行使用内存较少的程序时比较明显。对于内核版本大于或等于 5.19 的版本，`memory.peak` 会被采用。

同时，如果本程序在容器中运行，容器中的进程会被移到 /api cgroup v2 层级中来开启 cgroup v2 嵌套支持。

在 `systemd` 为 `init` 的发行版中运行时，`go-judge` 会使用 `dbus` 通知 `systemd` 来创建一个临时 `scope` 作为 `cgroup` 的根。

在高于 5.7 的内核中运行时，`go-judge` 会尝试更快的 `clone3(CLONE_INTO_CGROUP)` 和 `vfork` 方法.

#### 内存使用

`go-judge` 由 Go 运行时自动回收内存。负载下降后，运行时会逐步将空闲内存归还给操作系统，进程的常驻内存（RSS）可能需要几分钟才会下降。

如需控制主进程中由 Go 运行时管理的内存，可设置环境变量 [`GOMEMLIMIT`](https://go.dev/doc/gc-guide#Memory_limit)。这是软限制，进程的 RSS 可能超过该值。请根据并发数和输入输出大小评估内存需求，并为沙箱进程、内存映射文件和临时文件系统（包括 Linux 上默认用于文件缓存的 `/dev/shm`）预留空间。
