#!/bin/sh
# Called after the Docker entrypoint has dropped privileges. The server replaces
# its own executable, so it must be launched directly from a writable directory.
set -eu

die() { echo "Sub2API runtime: $*" >&2; exit 1; }
image=$1
volume=$2
shift 2
[ "$(id -u)" != 0 ] || die 'refusing to launch a writable executable as root'
[ -d "$volume" ] && [ ! -L "$volume" ] && [ -w "$volume" ] || die "not a writable volume: $volume"

# Isolate base images so a re-create cannot undo a UI update. Switching back to
# an earlier image resumes that image's slot, not the last image's executable.
digest=$(sha256sum "$image")
slot="$volume/${digest%% *}"
active="$slot/sub2api"
backup="$active.backup"
for path in "$slot" "$active" "$backup"; do
    [ ! -L "$path" ] || die "unexpected symlink: $path"
done
for path in "$active" "$backup"; do
    if [ -e "$path" ] && [ ! -f "$path" ]; then die "not a regular file: $path"; fi
done

install_binary() {
    tmp=$(mktemp "$slot/.install-XXXXXX")
    trap 'rm -f "$tmp"' EXIT
    cp "$1" "$tmp"
    chmod 0755 "$tmp"
    timeout 20 "$tmp" -version >/dev/null 2>&1 || die "preflight failed: $1 (check architecture and noexec)"
    mv -f "$tmp" "$active"
    trap - EXIT
}

new=0
if [ ! -d "$slot" ]; then
    (umask 077; mkdir "$slot")
    new=1
fi
[ -w "$slot" ] || die "not writable by the application user: $slot"
case "${1:-}" in
    --restore-image) install_binary "$image"; exit 0 ;;
    --restore-backup)
        [ -f "$backup" ] || die 'no local backup for this base image'
        install_binary "$backup"
        exit 0 ;;
esac

if [ "$new" = 1 ]; then
    install_binary "$image"
elif [ ! -f "$active" ] && [ -f "$backup" ]; then
    # Interrupted between the updater's two renames. Do not fall back further
    # to the image: it may be much older than the current migration level.
    echo 'Sub2API runtime: restoring interrupted binary swap from local backup' >&2
    install_binary "$backup"
else
    [ -f "$active" ] && [ -x "$active" ] && timeout 20 "$active" -version >/dev/null 2>&1 ||
        die 'stored executable missing or unusable; stop the service and see deploy/FORK.md'
fi

export SUB2API_EXECUTABLE_PATH="$active"
exec "$active" "$@"
