# Seccomp profiles

## Moby source and license

`moby-default.json` is a vendored snapshot derived from Moby's default
seccomp profile:

- Source: <https://github.com/moby/profiles/blob/main/seccomp/default.json>
- License: Apache License 2.0, as specified by the Moby Profiles repository:
  <https://github.com/moby/profiles/blob/main/LICENSE>

The generated `moby.yaml` contains go-judge-specific architecture processing
and deliberately removes selected unused, high-risk syscall groups; see
`cmd/seccomp-convert/main.go` for those changes.

`moby.yaml` is generated from `moby-default.json`:

```sh
go run ./cmd/seccomp-convert \
  -input seccomp/moby-default.json \
  -output seccomp/moby.yaml
```

The YAML schema has a top-level `default_action`, a shared `base` policy, and
per-architecture additions. An optional top-level `workload` policy adds a
second filter. This abbreviated example shows the structure.

```yaml
default_action: errno
base:
  syscalls: [...]
architectures:
  x86_64:
    syscalls: [...]
  aarch64:
    syscalls: [...]
workload:
  default_action: allow
  base:
    syscalls:
      - names: [clone3]
        action: errno
        errno: ENOSYS
```

The converter puts only syscall groups common to every supported architecture
in `base`, and resolves Moby architecture selectors into each architecture's
additions. Within each section the converter emits errno exceptions first,
then conditional allows, then unconditional allows. This lets matching
argument checks return before scanning the long syscall lists. The order
within each kind is stable.

Runtime loading processes `base` first, then the selected architecture.
It preserves the order in the YAML file, including custom profiles.

Use `position` for the zero-based syscall argument index. The loader also
accepts profiles using the legacy `argument` spelling throughout. Mixing the
two is an error. Indices range from 0 through 5. An omitted index or
comparison value defaults to zero. Supply YAML integers for indices,
values and masks. Decimal and hexadecimal integers are accepted. Quoted
numbers, fractions, nulls, negatives and overflow are rejected. An explicit
`errno` must be a symbolic name such as `EACCES`.

The loader decodes a single YAML document and compiles its ordered groups
with `github.com/criyle/go-seccomp`. Unknown fields and duplicate keys are
errors. The first matching group wins. Unconditional `names` and individual
`names_with_args` entries are alternatives. All `arguments` in a single
entry must match.

Each condition accepts an optional integer `width` of `32` or `64`.
Comparisons are unsigned and default to 64 bits on every architecture.
`width: 32` compares only the low 32 bits of that argument. Both `value`
and `mask` must fit the selected width. For example, a condition on a
32-bit file descriptor can share a rule with a full-width byte count.

```yaml
- name: read
  arguments:
    - {position: 0, width: 32, operation: Equal, value: 3}
    - {position: 2, width: 64, operation: LessOrEqual, value: 4096}
```

Use `width: 32` only when the upper bits should be ignored. To require
zero upper bits, use a full-width `LessOrEqual` check against `0xffffffff`
or compare against individual full-width constants.

The converter rejects repeated argument indices in an input OCI rule
because runtime implementations differ in how they interpret them.
A zero or omitted `valueTwo` in an OCI masked comparison emits `BitsNotSet`.
For nonzero `valueTwo`, the converter emits `MaskedEqual` with the OCI
`value` as `mask` and `valueTwo` as the comparison value. For example,
this condition requires the lowest four bits of argument 1 to equal 3.

```yaml
- position: 1
  operation: MaskedEqual
  mask: 15
  value: 3
```

On arm64, the generated profile uses `newfstatat`. External profiles may
also use the previous name `fstatat`. For compatibility with earlier
generated profiles, the loader omits the 19 obsolete 32-bit time64 entries
from unconditional arm64 allow lists. Unsupported names in restrictions
still cause an error. Regenerate external copies to remove these entries.

The default profile is embedded into the go-judge binary. Pass `-seccomp-conf
<path>` to use an external profile instead.

A syscall group with `action: errno` accepts an optional `errno` field.
Use the canonical Linux error name for the target architecture, in uppercase.
Omitting the field preserves the default `EPERM`. Unknown names and use with
other actions are configuration errors. This applies to both `names` and
`names_with_args` groups. The top-level `default_action` is unchanged.

```yaml
base:
  syscalls:
    - names: [copy_file_range]
      action: errno
      errno: ENOSYS
    - names: [sendfile, splice]
      action: errno
      errno: EINVAL
```

In the generated profile, `copy_file_range` returns `ENOSYS`.
OpenJDK and libuv can then try `sendfile`. Both `sendfile`
(including 32-bit `sendfile64`) and `splice` return `EINVAL` to signal
unsupported descriptors. This permits buffered fallback in libuv and Go
where `ENOSYS` alone is insufficient. The filter never executes these calls.
`tee` and `vmsplice` still return `EPERM`. Regenerate external profiles
and update the binary together to get these defaults.

The generated policy is intentionally stricter than the Moby baseline. In
addition to `personality`, it denies unused groups for cross-process
inspection/control, fileless executable loading, legacy x86 execution state,
device-node creation, filesystem event attachment, cross-process
signaling/scheduling, legacy asynchronous I/O, alternate filesystem/mount
interfaces, and kernel-mediated data transfer. The source list in
`cmd/seccomp-convert/main.go` documents the rationale for each group.
The legacy asynchronous I/O exclusions include `io_pgetevents_time64`
on i386 and ARM. Regenerate external profiles to apply this exclusion.

Socket creation is limited to the observed `AF_UNIX`, `AF_INET`, and `AF_INET6`
families; `socketpair` is limited to `AF_UNIX`. On i386, `socketcall` cannot be
filtered by socket family because it passes its arguments through a pointer, so
the `socket` and `socketpair` multiplexed operations are denied.

The inherited filter returns `EPERM` for [`prctl(PR_SET_SECCOMP)`](https://man7.org/linux/man-pages/man2/PR_SET_SECCOMP.2const.html).
This rule precedes the general `prctl` allow and compares argument 0 with
`width: 32` because Linux takes the [option as an int](https://codebrowser.dev/linux/linux/kernel/sys.c.html#2518).
Other operations, including `PR_SET_NO_NEW_PRIVS`, `PR_GET_SECCOMP` and
`PR_SET_NAME`, remain available. Both launch paths use `seccomp(2)` to
install filters, so only the workload layer blocks that syscall.

The inherited filter allows eight `ioctl` request numbers. Each rule uses
`Equal` with `width: 32` on argument 1, matching the kernel's unsigned
request type. This accepts both zero-extended and sign-extended `TCGETS2`
requests. Upper bits cannot turn a blocked request into an allowed one.

| Request | Number | Use |
| --- | --- | --- |
| `TCGETS` | `0x5401` | Read terminal settings |
| `TCGETS2` | `0x802c542a` | Read extended terminal settings (glibc 2.43) |
| `TIOCSCTTY` | `0x540e` | Establish the controlling terminal during TTY setup |
| `TIOCGPGRP` | `0x540f` | Query the foreground process group |
| `TIOCGWINSZ` | `0x5413` | Query terminal size and support musl `isatty()` |
| `FIONREAD` | `0x541b` | Query readable bytes |
| `FIONBIO` | `0x5421` | Set nonblocking I/O |
| `FIOCLEX` | `0x5451` | Set close-on-exec |

Other requests, including `TIOCSTI` and `TIOCLINUX`, return `EPERM`.
All eight requests remain available to workloads with pipes or `tty: true`.
Linux still enforces [controlling terminal permissions](https://man7.org/linux/man-pages/man2/TIOCSCTTY.2const.html).
Keep unrelated host terminals out of the sandbox. Requests to change
terminal size (`TIOCSWINSZ`) or terminal settings (`TCSETS`) remain blocked.
See the [workload observations](ioctl-observation.md).

If you use `-seccomp-conf`, regenerate the external profile or update its
`ioctl` rules when upgrading. The loader preserves custom rules. The old
pair of 64-bit `NotEqual` comparisons does not reliably block the two
requests because Linux uses only the low 32 bits of the request number.

## Workload policy

The container init installs the top-level filter after namespace and filesystem
initialization. Each child inherits it. After terminal and cgroup setup, the
launcher installs the optional `workload` filter before executing the command.
Its descendants inherit both filters. A workload allow cannot grant access
denied by the inherited filter. Linux uses the [highest-precedence action](https://man7.org/linux/man-pages/man2/seccomp.2.html)
and takes the newest result for equal precedence, including its errno.

The same group syntax, argument widths, and errno names apply in both layers.
The workload must specify a `default_action` and at least one applicable group.
Omit its `architectures` map to use its `base` groups on all supported ABIs.
If supplied, the map must include the native architecture. The top-level
architecture map remains required. Use one argument spelling across both layers.

The embedded workload policy allows calls through to the inherited filter
except for these restrictions.

| Workload call | Result | Reason |
| --- | --- | --- |
| `clone3` | `ENOSYS` | Flags are behind a pointer. [glibc can fall back to clone](https://codebrowser.dev/glibc/glibc/sysdeps/unix/sysv/linux/clone-internal.c.html). |
| `clone` with any bit in `0x7e020000` | `EPERM` | Blocks new cgroup, IPC, network, mount, PID, user and UTS namespaces. Ordinary forks and threads remain available. |
| `unshare` | `EPERM` | Namespace setup is complete. |
| `seccomp` | `EPERM` | The launcher has installed the final filter. This also blocks queries through `seccomp(2)`. |

The legacy [clone ABI](https://man7.org/linux/man-pages/man2/clone.2.html) uses the low
byte for the exit signal. The mask therefore excludes `CLONE_NEWTIME`.
Programs requiring `clone3` without fallback, `unshare`, or their own seccomp
filters may fail. The inherited filter already denies `setns`.

Existing external profiles without `workload` retain one filter. Regenerate
them to pick up both layers. If updating manually, include the base
`PR_SET_SECCOMP` denial before any general `prctl` allow and copy the
`workload` section. The inherited policy must allow the
`seccomp` call used to install the second filter. Installation failure aborts
the launch. If configuring a separate container init binary, package it
with the matching server version.
The runner configuration reports `seccomp` and `workloadSeccomp` separately.
Disabling seccomp disables both.

## Local development

The default build uses the released go-seccomp and go-sandbox versions
pinned in `go.mod`. If your workspace includes local copies, run
`GOWORK=off go test ./env ./cmd/seccomp-convert` to check the loader,
compiled decisions and converter against the released modules.
The integration suite requires a running local go-judge instance as
described in [the integration test guide](../integration_test/README.md).
