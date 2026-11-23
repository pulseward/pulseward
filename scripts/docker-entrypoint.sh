#!/bin/sh
set -eu
if [ -z "${PULSEWARD_SECRET_KEY:-}" ]; then
    key=/var/lib/pulseward/secret-key
    if [ ! -e "$key" ]; then
        umask 077
        tmp=$(mktemp "$key.XXXXXX")
        trap 'rm -f "$tmp"' EXIT
        head -c 32 /dev/urandom | base64 > "$tmp"
        ln "$tmp" "$key" || test -f "$key"
        rm -f "$tmp"
        trap - EXIT
    fi
    PULSEWARD_SECRET_KEY=$(cat "$key")
    export PULSEWARD_SECRET_KEY
fi
if [ -n "${PGPASSWORD_FILE:-}" ]; then
    PGPASSWORD=$(cat "$PGPASSWORD_FILE")
    export PGPASSWORD
fi
exec pulseward "$@"
