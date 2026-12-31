# Sourced by the Linux test job. Expose only individual preinstalled toolchains
# outside /usr, never a runner home or the entire hosted tool cache.
mount_toolchain() {
    local root="$1"
    [[ "$root" == /usr/* ]] && return 0
    printf '  - type: bind\n    source: %s\n    target: %s\n    readonly: true\n' "$root" "$root" >> "$test_mount"
}

test_mount=$(mktemp)
head -n 1 mount.yaml > "$test_mount"
HYDRO_GO="$(go env GOROOT)/bin/go"
export HYDRO_GO
mount_toolchain "${HYDRO_GO%/bin/go}"
if command -v rustc >/dev/null; then
    HYDRO_RUSTC="$(rustc --print sysroot)/bin/rustc"
    export HYDRO_RUSTC
    mount_toolchain "${HYDRO_RUSTC%/bin/rustc}"
fi
if [[ -n "${JAVA_HOME:-}" ]]; then
    export HYDRO_JAVA="$JAVA_HOME/bin/java"
    mount_toolchain "$JAVA_HOME"
fi
for pypy in "$RUNNER_TOOL_CACHE"/PyPy/*/*/bin/pypy3; do
    if [[ -x "$pypy" ]]; then
        export HYDRO_PYPY3="$pypy"
        mount_toolchain "${pypy%/bin/pypy3}"
        break
    fi
done
tail -n +2 mount.yaml >> "$test_mount"
