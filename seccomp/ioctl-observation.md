# Compiler and program ioctl observation

The inherited policy permits the same eight requests during startup and workload
execution, with pipes or PTYs. The launcher uses `TIOCSCTTY` for TTY setup.
The workload filter leaves this request subject to normal kernel permission
checks. The observations below describe how the list was chosen.

## Method

- Host: Linux, x86_64.
- Corpus: the 16 language configurations and sample programs in `go-judge-demo/src/constants/languageConfig.ts`.
- Coverage: each configured compile command and run command, 32 commands total.
- Tracing: `strace -f -qq -v -s 256 -e trace=ioctl`, so child compiler/runtime processes are included.
- Execution used pipes for standard input/output/error, not a PTY. The input was `1 2\n`.
- Counts below are from the original compile/run pass. Two environment adjustments were separately checked: TypeScript compilation passed after adding temporary ambient Node declarations; PHP produced the expected result when run with `short_open_tag=On`.

## Requests observed

| Request     | x86_64 request value | Calls | Argument / result notes                                                                                       |
| ----------- | -------------------: | ----: | ------------------------------------------------------------------------------------------------------------- |
| `TCGETS`    |             `0x5401` |   396 | Third argument was a pointer. All calls returned `ENOTTY` because the tested standard descriptors were pipes. |
| `TIOCGPGRP` |             `0x540f` |     2 | Third argument was a pointer. Both calls returned `ENOTTY`.                                                   |
| `FIONREAD`  |             `0x541b` |     2 | Third argument pointed to an integer; both calls returned `0`.                                                |
| `FIONBIO`   |             `0x5421` |     7 | Third argument values were `[1]` (5 calls) and `[0]` (2 calls); all returned success.                         |
| `TIOCSTI`   |             `0x5412` |     0 | Not observed in this corpus.                                                                                  |
| `TIOCLINUX` |             `0x541c` |     0 | Not observed in this corpus.                                                                                  |

## Calls by language and phase

Counts are calls, not unique argument pointers. `—` means no ioctl call was recorded.

| Language   | Compile                         | Run                          |
| ---------- | ------------------------------- | ---------------------------- |
| C          | `TCGETS` × 15                   | —                            |
| C++        | `TCGETS` × 19                   | —                            |
| Go         | —                               | —                            |
| JavaScript | —                               | `TCGETS` × 5; `FIONBIO` × 1  |
| TypeScript | `TCGETS` × 5; `FIONBIO` × 2     | `TCGETS` × 5; `FIONBIO` × 1  |
| Java       | `TCGETS` × 2                    | `TCGETS` × 2; `FIONREAD` × 2 |
| Pascal     | `TCGETS` × 10                   | —                            |
| Python     | `TCGETS` × 34                   | `TCGETS` × 13                |
| Haskell    | `TCGETS` × 105; `TIOCGPGRP` × 2 | —                            |
| Rust       | `TCGETS` × 23; `FIONBIO` × 3    | —                            |
| Ruby       | —                               | `TCGETS` × 128               |
| PHP        | —                               | `TCGETS` × 21                |
| C#         | `TCGETS` × 1                    | `TCGETS` × 1                 |
| Perl       | —                               | `TCGETS` × 4                 |
| Perl 6     | —                               | `TCGETS` × 3                 |
| OCaml      | —                               | —                            |

## Test notes

- The original TypeScript compile command exited 2 on this host because its global `tsc` installation could not resolve the `require` and `process` Node declarations. It still emitted JavaScript, and the run command exited 0. Repeating compilation with temporary ambient Node declarations made the exact compile command exit 0; the sample program printed `3`.
- The original PHP command exited 0, but this host has short PHP tags disabled, so the sample source was printed instead of executed. Running the same sample with `short_open_tag=On` printed `3` and exited 0.
- All other original compile and run commands exited 0; the arithmetic samples printed `3` (with expected newline differences).
- This traces the language samples directly on the Debian host. It does not exercise go-judge's seccomp filter or its PTY-enabled mode.

## Follow-up with go-judge on Linux amd64

Temporary `-seccomp-conf` overrides replaced the previous `ioctl` rule with
one full-width equality rule per permitted request. All other rules stayed
unchanged. The four requests observed above were insufficient for the
integration suite.

- The Hydro Python and Python 3 cases failed to open the compiled file.
  A separate trace of Python loading bytecode showed `FIOCLEX` (`0x5451`).
- The TTY sanity case failed during process setup. The sandbox uses
  `TIOCSCTTY` (`0x540e`) to establish a controlling terminal.

Adding both requests to the four observed above passed all 28 Hydro cases
and 13 other integration suites, including the TTY case. This establishes
compatibility for that test run only. Other runtimes, architectures and
interactive programs may require additional requests.

## Comparing pipe and PTY requests

On Linux amd64, the 28 Hydro cases were run through a local judge with
the same compile and run commands, newline input and output collectors.
The paired runs varied the request's `tty` flag. The previous profile
provided a baseline for observing calls that the six-request policy
would deny. All 28 cases passed with each mode, including a separate
untraced PTY run with the new profile.

| Observation with the previous profile | Pipes | `tty: true` |
| --- | --- | --- |
| `TIOCSCTTY` during sandbox setup | 0 | 52 successful |
| `TIOCGWINSZ` in workloads | 9 returned `ENOTTY` | 50 successful |
| `TCSETS` in workloads | 0 | 6 successful |
| `TIOCGPTN` in Node.js | 0 | 2 returned `ENOTTY` |

The judge also used `TIOCGPTN` and `TIOCSPTLCK` to prepare the PTY master
outside the workload filter. That setup does not require granting those
requests to submitted programs.

The full runs used `strace -ff --seccomp-bpf`. To capture requests rejected
by the filter, Bash, Node.js, C++ and Python 3 were traced again without
`--seccomp-bpf`. The six-request profile returned `EPERM` for workload requests
including `TIOCGWINSZ`, `TCSETS` and `TIOCGPTN` in PTY mode. The programs
still produced the expected output. Programs that rely on these operations
can behave differently. The current profile also allows the window-size
query described below.

## Extended terminal queries

The original six requests covered the traced toolchains. On Ubuntu 26.04,
glibc 2.43 uses `TCGETS2` to read terminal settings. Denying this query
broke Python terminal detection and GCC color diagnostics in PTY mode.
The integration test now calls `TCGETS2` directly on all three standard
descriptors, including on older libc versions. It expects success on a
PTY and `ENOTTY` on pipes. Terminal-setting writes remain blocked.

## musl compatibility

On Linux amd64, a static musl 1.2.5 program passed a sign-extended
`TCGETS2` request to `ioctl`. The seven-request profile in v1.15.0
returned `EPERM` because it compared all 64 bits. Comparing the low 32
bits fixed the direct query. The same program's `isatty()` still returned
false on a PTY until the profile also allowed `TIOCGWINSZ`.

The current integration tests check the signed request, terminal detection
and window-size reads on PTYs and pipes. The filter still denies
`TIOCSWINSZ`, which would change the window size.
