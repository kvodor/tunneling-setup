#!/bin/bash
# =============================================================================
# auto_update_mikrotik_ips.sh
#
# Refreshes the VPN destination IP lists on the MikroTik router.
#
# The refresh itself runs ON the router: the RouterOS script 'vpn-ips-update'
# downloads the GitHub IP lists (ipverse ASN data), parses them and rebuilds the
# address lists vpn-youtube / vpn-instagram / vpn-telegram / vpn-linkedin and
# their union vpn-dst (used by the mangle/raw rules).
# A scheduler entry ('vpn-ips-update', daily 04:30) runs it automatically, so
# this script is only needed for an on-demand refresh.
#
# Usage
#   bash auto_update_mikrotik_ips.sh            # refresh now + show list sizes
#   bash auto_update_mikrotik_ips.sh --verify   # only show the current state
#
# The heavy lifting (REST transport, RouterOS source of vpn-ips-update) lives in
# setup-mikrotik-routing.sh - this script is a thin wrapper around it.
# =============================================================================
set -uo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MAIN="$DIR/setup-mikrotik-routing.sh"

case "${1:---update}" in
  --verify) exec bash "$MAIN" --verify ;;
  *)        exec bash "$MAIN" --update ;;
esac
