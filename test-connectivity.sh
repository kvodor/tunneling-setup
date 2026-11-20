#!/bin/bash
# =============================================================================
# test-connectivity.sh
#
# Acceptance test for the tunnel routing: runs `mikrotik-routing --test`, which
# requests YouTube, Instagram, LinkedIn, Telegram, Cardinal
# (client.cardinaltrusted.com), the Modirum 3DS ACS (acs.3ds.modirum.com) and the
# Guitar Pro CDN (assets-wp.guitar-pro.eu) over https from this host and verifies
#     * the HTTP status (403 is accepted for the Cloudflare fronted
#       client.cardinaltrusted.com; the Modirum ACS answers a plain GET of "/"
#       with a stream reset and the Guitar Pro CDN answers 404 on "/", so for both
#       of them robots.txt is used) and a plausible response size,
#     * the expected page markers (youtube / instagram / linkedin / telegram),
#     * that the remote IP of every connection is covered by the router's vpn-dst
#       address list (i.e. the traffic really goes through the tunnel).
#
# Usage: bash test-connectivity.sh
# Exit code: 0 = all checks passed, >0 = number of failed checks.
#
# Run this on a client whose default gateway is the MikroTik (192.168.88.1), e.g.
# on the Windows/WSL host 192.168.88.28.
# =============================================================================
set -uo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="$DIR/mikrotik-routing"

if [ ! -x "$BIN" ]; then
  echo "mikrotik-routing not found at $BIN - build it:" >&2
  echo "  cd \"$DIR\" && go build -o mikrotik-routing ./cmd/mikrotik-routing" >&2
  exit 2
fi

echo "Tunnel connectivity test - topology is described in README.md"
"$BIN" --test
rc=$?
if [ "$rc" -eq 0 ]; then
  echo "RESULT: OK - all resources are reachable through the tunnel"
else
  echo "RESULT: $rc check(s) FAILED"
fi
exit "$rc"
