#!/bin/sh
set -eu

PG_DSN="${ARTEX_PG:?ARTEX_PG must be set}"

# First-run initialization: create an engagement if none exists. Its output
# describes a host stdio setup; the banner serve prints covers Docker.
# Retries handle the case where PG is still starting (standalone docker run
# without compose healthchecks).
if [ ! -f /app/data/.artex.json ]; then
    echo "[artex] first run, initializing engagement..."
    i=0
    while [ "$i" -lt 30 ]; do
        if /app/artex-cc init \
            --pg "$PG_DSN" \
            --data /app/data \
            --goal "${ARTEX_GOAL:-Pentest engagement}" >/dev/null 2>&1; then
            break
        fi
        sleep 1
        i=$((i + 1))
    done
    if [ ! -f /app/data/.artex.json ]; then
        echo "[artex] failed to initialize after 30s" >&2
        exit 1
    fi
    echo "[artex] engagement initialized"
fi

# The proxy listens on every container interface so the published port
# reaches it, so clients from outside the container must send credentials.
# Unless ARTEX_PROXY_AUTH is set, they are generated once and kept in the
# data volume.
if [ -z "${ARTEX_PROXY_AUTH:-}" ]; then
    if [ ! -s /app/data/proxy-auth ]; then
        (umask 077 && printf 'artex:%s\n' "$(tr -dc 'A-Za-z0-9' </dev/urandom | head -c 32)" >/app/data/proxy-auth)
    fi
    ARTEX_PROXY_AUTH="$(cat /app/data/proxy-auth)"
    export ARTEX_PROXY_AUTH
fi

exec /app/artex-cc serve \
    --listen :9400 \
    --pg "$PG_DSN" \
    --data /app/data \
    --proxy "${ARTEX_PROXY:-0.0.0.0:8788}" \
    --web \
    "$@"
