#!/bin/bash
# =============================================================================
# auto_update_mikrotik_ips.sh
#
# Thin wrapper around the binary: refreshes the VPN destination IP lists on the
# MikroTik router (runs `mikrotik-routing --update`).
#
# The refresh itself runs ON the router: the RouterOS script 'vpn-ips-update'
# downloads the prefix lists, resolves the hostnames and reads the wildcard zones
# defined in routing.yml, and stages everything in 'vpn-stage'; the second script
# 'vpn-ips-apply' rebuilds the service lists, 'vpn-dst-build' rebuilds the union
# vpn-dst (read by the mangle/raw rules). 'vpn-host-sync' tops up the wildcard
# zones every few minutes, so this script is only needed for an on-demand refresh.
#
# Usage
#   bash auto_update_mikrotik_ips.sh            # refresh now + show list sizes
#   bash auto_update_mikrotik_ips.sh --verify   # only show the current state
#
# Build the binary first: cargo build --release && cp target/release/mikrotik-routing .
# =============================================================================
set -uo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="$DIR/mikrotik-routing"

if [ ! -x "$BIN" ]; then
  echo "mikrotik-routing not found at $BIN - build it:" >&2
  echo "  cd \"$DIR\" && cargo build --release && cp target/release/mikrotik-routing ." >&2
  exit 2
fi

case "${1:---update}" in
  --verify) exec "$BIN" --verify ;;
  *)        exec "$BIN" --update ;;
esac
