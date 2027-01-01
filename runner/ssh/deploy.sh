# Fixed SSH command. Only a digest, byte count and binary travel over stdin.
set -eu
umask 077
fail() { printf 'QH1 %s\n' "$1"; exit 1; }
case "$(uname -s)/$(uname -m)" in
    Linux/x86_64|Linux/amd64) arch=amd64 ;;
    Linux/aarch64|Linux/arm64) arch=arm64 ;;
    *) fail platform ;;
esac
case "${HOME:-}" in /*) ;; *) fail path ;; esac
dir="$HOME/.local/bin"
manual="$dir/qh-runner"
marker="$dir/.qh-runner.sha256"
versions="$dir/.qh-runners"
check_paths() {
    for path in "$HOME/.local" "$dir" "$manual" "$marker" "$versions"; do
        [ ! -L "$path" ] || fail path
    done
    [ ! -e "$versions" ] || [ -d "$versions" ] || fail path
}
check_paths
if [ -e "$manual" ] && [ ! -e "$marker" ]; then
    [ -f "$manual" ] && [ -x "$manual" ] || fail path
    printf 'QH1 manual\n'
    exec "$manual" bridge
fi
for tool in sha256sum mktemp head chmod mkdir ln rm; do
    command -v "$tool" >/dev/null || fail tools
done
digest() {
    sum=$(sha256sum < "$1") || return 1
    printf '%s' "${sum%% *}"
}
valid_digest() {
    case "$1" in *[!0-9a-f]*) return 1 ;; esac
    [ "${#1}" = 64 ]
}
# Do not adopt an unmarked executable, including one added during consent.
check_legacy() {
    if [ -e "$manual" ]; then
        [ -f "$manual" ] && [ -x "$manual" ] && [ -f "$marker" ] || fail changed
        read -r installed previous < "$marker" || fail changed
        actual=$(digest "$manual") || fail checksum
        [ "$actual" = "$installed" ] || [ "$actual" = "$previous" ] || fail changed
    fi
}
check_legacy
state=missing
if [ -e "$manual" ]; then
    state=managed
else
    for file in "$versions"/qh-runner-*; do
        if [ -f "$file" ] && [ ! -L "$file" ] && valid_digest "${file##*qh-runner-}"; then
            state=managed
            break
        fi
    done
fi
printf 'QH1 %s %s\n' "$arch" "$state"
read -r wanted size
valid_digest "$wanted" || fail checksum
case "$size" in ''|0|*[!0-9]*) fail transfer ;; esac
runner="$versions/qh-runner-$wanted"
check_paths
check_legacy
[ ! -L "$runner" ] || fail path
if [ ! -e "$runner" ]; then
    mkdir -p "$versions" || fail path
    tmp=$(mktemp "$versions/.upload.XXXXXXXX") || fail path
    trap 'rm -f "$tmp"' EXIT
    trap 'exit 1' HUP INT TERM PIPE
    printf 'QH1 upload\n'
    head -c "$size" > "$tmp" || fail transfer
    [ "$(digest "$tmp")" = "$wanted" ] || fail checksum
    chmod 0700 "$tmp" || fail path
    # Exercise the actual session entry point with EOF before publishing.
    probe=$("$tmp" session </dev/null) || fail startup
    [ "$probe" = "QH1 ready" ] || fail startup
    check_paths
    check_legacy
    # Atomic create-only publication. If another uploader won, verify its
    # exact file below. Different versions never share a mutable pointer.
    ln -T "$tmp" "$runner" 2>/dev/null || [ -e "$runner" ] || fail path
    rm -f "$tmp"
    trap - EXIT HUP INT TERM PIPE
fi
[ ! -L "$runner" ] && [ -f "$runner" ] && [ -x "$runner" ] || fail path
[ "$(digest "$runner")" = "$wanted" ] || fail changed
exec "$runner" session
