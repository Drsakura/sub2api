#!/bin/sh
# Offline regression tests, no Docker or upstream credentials required.
set -eu
cd "$(dirname "$0")/../.."
runtime=deploy/fork-runtime.sh
if [ "$(id -u)" = 0 ]; then
    if sh "$runtime" /dev/null /tmp -version 2>/dev/null; then
        echo 'root invocation unexpectedly allowed' >&2; exit 1
    fi
    echo 'Rerun as an ordinary user for runtime tests.' >&2
    exit 1
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
base=$tmp/image
volume=$tmp/runtime
mkdir "$volume"

binary() {
    printf '%s\n' '#!/bin/sh' "version=$1" 'printf "%s : %s : %s\n" "$version" "$SUB2API_EXECUTABLE_PATH" "$*"' >"$2"
    chmod 0755 "$2"
}
run() { sh "$runtime" "$base" "$volume" "$@"; }
select_image() {
    binary "$1" "$base"
    hash=$(sha256sum "$base")
    active="$volume/${hash%% *}/sub2api"
}
expect() {
    actual=$(run -version 'two words')
    [ "$actual" = "$1 : $active : -version two words" ] || {
        echo "expected $1 in $active, got $actual" >&2; exit 1
    }
}
reject() {
    if run "$@" > /dev/null 2>&1; then
        echo "expected failure: $*" >&2; exit 1
    fi
}

select_image initial
expect initial
reject --restore-backup
mv "$active" "$active.backup"
binary online "$active"
expect online
expect online
select_image second
expect second
select_image initial
expect online
run --restore-backup
expect initial
binary online "$active.backup"
rm "$active"
expect online
printf '#!/bin/sh\nexit 1\n' >"$active"
reject -version
run --restore-image
expect initial
run --restore-backup
expect online
rm "$active" "$active.backup"
reject -version
run --restore-image
expect initial
if sh "$runtime" "$base" "$tmp/missing" -version >/dev/null 2>&1; then
    echo 'missing volume should fail' >&2; exit 1
fi
if [ "$(uname -s)" = Linux ]; then
    rm "$active"
    ln -s "$base" "$active"
    reject -version
    reject --restore-image
fi
echo 'fork runtime tests passed'
