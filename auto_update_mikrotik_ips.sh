#!/bin/bash
# =============================================================================
# auto_update_mikrotik_ips.sh
#
# Refreshes the VPN destination IP lists on the MikroTik router.
#
# The refresh itself runs ON the router: the RouterOS script 'vpn-ips-update'
# downloads the GitHub IP lists (ipverse ASN data), parses them and rebuilds the
# address lists vpn-youtube / vpn-instagram / vpn-telegram / vpn-linkedin /
# vpn-extra and their union vpn-dst (used by the mangle/raw rules). The lists
# that no ASN covers are filled by resolving their hostnames on the router:
# LinkedIn and Cardinal (both Cloudflare fronted), the Modirum 3DS ACS
# (acs*.3ds.modirum.com) and the Guitar Pro CDN (player-assets / assets-wp /
# assets-ps / msb-assets .guitar-pro.eu). The wildcard entries
# "*.3ds.modirum.com" and "*.guitar-pro.eu" additionally pick up every name of
# those zones from the router's DNS cache.
# Scheduling: 'vpn-ips-update' runs the daily refresh (04:30) and the light
# 'vpn-host-sync' job adds wildcard hostnames every few minutes, so this script
# is only needed for an on-demand refresh.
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
