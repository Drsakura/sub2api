#!/bin/sh
set -e

# Fix data directory permissions when running as root.
# Docker named volumes / host bind-mounts may be owned by root,
# preventing the non-root sub2api user from writing files.
if [ "$(id -u)" = "0" ]; then
    mkdir -p /app/data
    # Use || true to avoid failure on read-only mounted files (e.g. config.yaml:ro)
    chown -R sub2api:sub2api /app/data 2>/dev/null || true
    if [ "${SUB2API_PERSIST_UPDATES:-0}" = 1 ]; then
        # Never execute anything from the writable application volume as root.
        # Only the top-level mount may need fixing after volume creation.
        mkdir -p /app/runtime
        chown sub2api:sub2api /app/runtime
    fi
    # Re-invoke this script as sub2api so the flag-detection below
    # also runs under the correct user.
    exec su-exec sub2api "$0" "$@"
fi

# Compatibility: if the first arg looks like a flag (e.g. --help),
# prepend the default binary so it behaves the same as the old
# ENTRYPOINT ["/app/sub2api"] style.
if [ "${1#-}" != "$1" ]; then
    set -- /app/sub2api "$@"
fi

if [ "${SUB2API_PERSIST_UPDATES:-0}" = 1 ] && [ "${1:-}" = /app/sub2api ]; then
    shift
    exec /app/fork-runtime.sh /app/sub2api /app/runtime "$@"
fi

exec "$@"
