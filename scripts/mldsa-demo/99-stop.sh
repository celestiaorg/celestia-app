#!/usr/bin/env bash
# Stops the demo nodes. Pass --clean to delete the demo directory too.
source "$(dirname "$0")/env.sh"
pkill -f "$BIN start --home $DEMO" && ok "nodes stopped" || echo "no nodes running"
[ "${1:-}" = "--clean" ] && rm -rf "$DEMO" && ok "removed $DEMO"
