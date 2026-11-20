#!/bin/bash
# =============================================================================
# auto_update_mikrotik_ips.sh
#
# Thin wrapper around the Go binary: refreshes the VPN destination IP lists on the
# MikroTik router (runs `mikrotik-routing --update`).
#
# The refresh itself runs ON the router: the RouterOS script 'vpn-ips-update'
# downloads the GitHub IP lists (ipverse ASN data), resolves the hostnames that no
# ASN list covers and stages everything in 'vpn-stage'; the second script
# 'vpn-ips-apply' swaps it into vpn-youtube / vpn-instagram / vpn-telegram /
# vpn-linkedin / vpn-extra and their union vpn-dst (read by the mangle/raw rules).
# The wildcard entries "*.3ds.modirum.com" and "*.guitar-pro.eu" are topped up by
# 'vpn-host-sync' every few minutes, so this script is only needed for an
# on-demand refresh.
#
# Usage
#   bash auto_update_mikrotik_ips.sh            # refresh now + show list sizes
#   bash auto_update_mikrotik_ips.sh --verify   # only show the current state
#
# Build the binary first: go build -o mikrotik-routing ./cmd/mikrotik-routing
# =============================================================================
set -uo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="$DIR/mikrotik-routing"

if [ ! -x "$BIN" ]; then
  echo "mikrotik-routing not found at $BIN - build it:" >&2
  echo "  cd \"$DIR\" && go build -o mikrotik-routing ./cmd/mikrotik-routing" >&2
  exit 2
fi

case "${1:---update}" in
  --verify) exec "$BIN" --verify ;;
  *)        exec "$BIN" --update ;;
esac
