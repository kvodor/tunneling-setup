#!/bin/bash
# =============================================================================
# test-connectivity.sh
#
# Acceptance test for the tunnel routing: requests YouTube, Instagram, LinkedIn
# and Telegram resources over https from this host and verifies
#     * HTTP status 200 and a plausible response size,
#     * expected page markers (youtube / instagram / linkedin / telegram),
#     * that the remote IP of every connection is covered by the router's
#       vpn-dst address list (i.e. the traffic really goes through the tunnel).
#
# Usage: bash test-connectivity.sh
# Exit code: 0 = all checks passed, >0 = number of failed checks.
#
# Run this on a client whose default gateway is the MikroTik (192.168.88.1),
# e.g. on the Windows/WSL host 192.168.88.28. The checks themselves live in
# setup-mikrotik-routing.sh (--test) so that configuration and validation stay
# in one place.
# =============================================================================
set -uo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MAIN="$DIR/setup-mikrotik-routing.sh"

echo "Tunnel connectivity test - topology is described in README.md"
bash "$MAIN" --test
rc=$?
if [ "$rc" -eq 0 ]; then
  echo "RESULT: OK - all resources are reachable through the tunnel"
else
  echo "RESULT: $rc check(s) FAILED"
fi
exit "$rc"
