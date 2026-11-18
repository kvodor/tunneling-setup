#!/bin/bash
# =============================================================================
# setup-mikrotik-routing.sh
#
# Re-runnable (idempotent) configuration of MikroTik routing through the
# RaspberryPi -> VPS OpenConnect tunnel for selected resources:
#     YouTube (youtube.com, googlevideo.com, ...)
#     Instagram (instagram.com, *.cdninstagram.com, ...)
#     LinkedIn (linkedin.com, *.licdn.com, ...)
#     Telegram (telegram.org, t.me, ...)
#     Cardinal (client.cardinaltrusted.com, 3-D Secure / CardinalCommerce)
#     Modirum  (*.3ds.modirum.com, 3-D Secure ACS of Modirum MDpay)
#     GuitarPro (*.guitar-pro.eu, player asset hosts of Guitar Pro)
#
# Transport: RouterOS 7 REST API (no sshpass/ssh needed).
# Verified on RouterOS 7.23.2 (RB2011UiAS-2HnD), MikroTik 192.168.88.1.
#
# What it does
#   1. removes the legacy "per-prefix route" configuration of the earlier attempt
#      (172 static routes in the main table via 192.168.88.186, old address
#      lists toVPN / toVPN-Telegram, old update-vpn-ips script + scheduler);
#   2. creates routing table 'vpn' + default route via the RaspberryPi in it;
#   3. creates a union address list vpn-dst and the per-service lists
#      vpn-youtube / vpn-instagram / vpn-telegram / vpn-linkedin / vpn-extra;
#   4. creates one mangle rule marking routing for LAN -> vpn-dst traffic;
#   5. creates two raw 'notrack' rules - the RaspberryPi answers LAN clients
#      directly (asymmetric path), so the router must not conntrack this
#      traffic, otherwise "forward drop invalid" kills the clients' ACKs;
#   6. installs the router-side scripts vpn-ips-update (stage 1: fetch the lists
#      and resolve hostnames) and vpn-ips-apply (stage 2: swap them into the live
#      lists) with the daily scheduler that runs both, plus vpn-host-sync - a
#      light job that re-reads the DNS cache every few minutes to pick up
#      wildcard hostnames (*.3ds.modirum.com, *.guitar-pro.eu) as soon as a
#      client resolved them;
#   7. fills the address lists from GitHub IP lists (ASN data from ipverse);
#   8. verifies the configuration and (with --test) runs curl acceptance tests.
#
# Usage
#   bash setup-mikrotik-routing.sh             # full setup + immediate IP refresh
#   bash setup-mikrotik-routing.sh --update    # only refresh IP lists now
#   bash setup-mikrotik-routing.sh --verify    # print configured state
#   bash setup-mikrotik-routing.sh --test      # curl acceptance tests
#   bash setup-mikrotik-routing.sh --cleanup   # remove everything this script made
#   bash setup-mikrotik-routing.sh --print-rsc # print the embedded RouterOS scripts
#
# Credentials
#   This file stores no secrets: the RouterOS login (MT_USER/MT_PASS) and the stand
#   parameters are read from .env next to the script - copy .env.example to .env and
#   fill it in (there are no built-in login/password defaults, and without them the
#   modes that talk to the router exit with code 2). ENV_FILE=<path> selects another
#   file. The RPI_*/VPS_* entries of .env are reference only (not used here).
#
# Notes
#   * Invoke with bash (Windows checkouts may use CRLF; the embedded RouterOS
#     source and .env are stripped of CR before use).
#   * Requires: bash, curl, python3 (python3 is used to build JSON payloads).
#
# --- end of usage
# =============================================================================

set -uo pipefail

# ------------------------------------------------------------------- .env file
# Credentials and stand parameters are not stored in this file - they are read
# from .env next to the script (template: .env.example). ENV_FILE=<path> selects
# another file. The file is sourced through a CR-stripped copy, because Windows
# editors write CRLF and a stray \r inside MT_PASS breaks the REST login.
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENV_FILE="${ENV_FILE:-$DIR/.env}"
ENV_FOUND=no
if [ -f "$ENV_FILE" ]; then
  ENV_TMP="$(mktemp)"
  tr -d '\r' < "$ENV_FILE" > "$ENV_TMP"
  set -a
  # shellcheck disable=SC1090
  . "$ENV_TMP"
  set +a
  rm -f "$ENV_TMP"
  ENV_FOUND=yes
fi

# ---------------------------------------------------------------- configuration
# Every value below may come from .env; the fallbacks are the stand defaults.
MIKROTIK="${MT_HOST:-192.168.88.1}"           # RouterOS REST API host
MT_USER="${MT_USER:-}"                        # required - set MT_USER in .env
MT_PASS="${MT_PASS:-}"                        # required - set MT_PASS in .env
LAN_SUBNET="${LAN_SUBNET:-192.168.88.0/24}"   # clients whose traffic is redirected to the tunnel
TUNNEL_GW="${TUNNEL_GW:-192.168.88.186}"      # raspberrypi.local (OpenConnect gateway)
TABLE="${TABLE:-vpn}"             # RouterOS routing table for tunnel traffic
DST_LIST="${DST_LIST:-vpn-dst}"   # union address list used by the mangle/raw rules
STAGE_LIST="${STAGE_LIST:-vpn-stage}"         # staging address list used by the updater
SCHED_TIME="${SCHED_TIME:-04:30:00}"          # daily IP-list refresh time
SYNC_INTERVAL="${SYNC_INTERVAL:-5m}"          # how often wildcard names are picked up
SETUP_SCRIPT="vpn-setup"
UPDATE_SCRIPT="vpn-ips-update"    # stage 1: fetch the IP lists / resolve hostnames
APPLY_SCRIPT="vpn-ips-apply"      # stage 2: swap the staged data into the live lists
SYNC_SCRIPT="vpn-host-sync"       # add wildcard hostnames seen in the DNS cache
SCHED_NAME="vpn-ips-update"       # internal object names are fixed (not in .env)
TAG="vpn-tunnel:"                 # tag (comment prefix) of every object we create

REST="http://$MIKROTIK/rest"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# ------------------------------------------------------------------- utilities
c_ok()   { printf '\033[32m%s\033[0m\n' "$*"; }
c_warn() { printf '\033[33m%s\033[0m\n' "$*"; }
c_err()  { printf '\033[31m%s\033[0m\n' "$*"; }
hdr()    { printf '\n\033[1m== %s ==\033[0m\n' "$*"; }

require_credentials() { # the RouterOS login lives in .env only - never in this file
  if [ -z "$MT_USER" ] || [ -z "$MT_PASS" ]; then
    c_err "RouterOS credentials are not set: fill MT_USER/MT_PASS in $ENV_FILE (template: .env.example)"
    exit 2
  fi
}

api_get()  { curl -s -m 30 -u "$MT_USER:$MT_PASS" "$REST$1"; }
api_send() { # api_send METHOD JSONFILE PATH
  local method="$1" json="$2" path="$3"
  curl -s -m 600 -u "$MT_USER:$MT_PASS" -H 'content-type: application/json' \
       -X "$method" --data-binary "@$json" "$REST$path"
}
api_del() { curl -s -m 60 -u "$MT_USER:$MT_PASS" -X DELETE "$REST$1"; }

py() { python3 -c "$1"; }

script_id() { # script_id NAME -> .id or empty
  api_get "/system/script?name=$1" \
    | py 'import sys,json;d=json.load(sys.stdin);print(d[0][".id"] if d else "")'
}

push_script() { # push_script NAME RSCFILE
  local name="$1" rsc="$2" id
  tr -d '\r' < "$rsc" > "$WORK/payload.rsc"
  python3 - "$name" "$WORK/payload.rsc" > "$WORK/payload.json" <<'PY'
import json, sys
name, path = sys.argv[1], sys.argv[2]
src = open(path, encoding='utf-8').read()
print(json.dumps({"name": name, "source": src,
                  "policy": "ftp,read,write,policy,test",
                  "comment": "vpn-tunnel: managed by setup-mikrotik-routing.sh"}))
PY
  id="$(script_id "$name")"
  if [ -n "$id" ]; then
    api_send PATCH "$WORK/payload.json" "/system/script/$id" >/dev/null
    echo "  RouterOS script '$name' updated"
  else
    api_send PUT "$WORK/payload.json" "/system/script" >/dev/null
    echo "  RouterOS script '$name' created"
  fi
}

run_script() { # run_script NAME - blocks until the router-side script has finished
  # NOTE: errors raised inside the RouterOS script are *not* written to the
  # router log when the script is started through the API - they are returned
  # in the API response, so the response must be inspected here.
  local id resp
  id="$(script_id "$1")"
  [ -z "$id" ] && id="$1"          # run by name if the .id lookup came back empty
  printf '{"number":"%s"}' "$id" > "$WORK/run.json"
  resp="$(api_send POST "$WORK/run.json" "/system/script/run")"
  if printf '%s' "$resp" | grep -q '"error"'; then
    # A transient '404 Not Found' / 'script not found' is seen occasionally
    # right after a script has been replaced. Nothing of the script ran in
    # that case, so retrying once with the plain name is safe.
    if printf '%s' "$resp" | grep -qE '"error":404|script not found'; then
      sleep 2
      printf '{"number":"%s"}' "$1" > "$WORK/run.json"
      resp="$(api_send POST "$WORK/run.json" "/system/script/run")"
      if ! printf '%s' "$resp" | grep -q '"error"'; then
        c_warn "RouterOS script '$1': first start failed, retry succeeded"
        return 0
      fi
    fi
    c_err "RouterOS script '$1' failed: $resp"
    return 1
  fi
  return 0
}

list_size() { # list_size LISTNAME
  api_get "/ip/firewall/address-list?list=$1" \
    | py 'import sys,json;print(len(json.load(sys.stdin)))'
}

show_log() { # show_log PREFIX - print router log lines whose message starts with PREFIX
  # Only the scripts' own ':log' lines are wanted here. The router also logs one
  # line per address-list add/remove ("address list entry added by
  # api:admin@::/script:vpn-ips-update") and the full script text on every
  # update - both are filtered out by the prefix match.
  api_get "/log" | PAT="${1:-}" py '
import sys, json, os
pat = os.environ.get("PAT", "")
for x in json.load(sys.stdin):
    m = x.get("message", "")
    if m.startswith(pat):
        print("   ", x.get("time"), m[:180].replace("\n", " "))'
}


# =============================================================================
#  Embedded RouterOS scripts (pushed to the router through the REST API)
# =============================================================================

# ---------------------------------------------------------------- vpn-setup.rsc
cat > "$WORK/vpn-setup.rsc" <<'RSC'
# vpn-setup - idempotent MikroTik configuration for tunnel routing (ROS 7)
# Managed by setup-mikrotik-routing.sh - do not edit on the router.
:local LAN "192.168.88.0/24"
:local GW  "192.168.88.186"
:local TBL "vpn"
:local DST "vpn-dst"
:local LISTS {"vpn-youtube";"vpn-instagram";"vpn-telegram";"vpn-linkedin";"vpn-extra";"vpn-dst";"vpn-stage"}

:log info "vpn-setup: begin"

# --- 1. legacy cleanup: per-prefix routes of the previous approach ----------
:local legacy [/ip route find where gateway=$GW and routing-table="main"]
:if ([:len $legacy] > 0) do={
  /ip route remove $legacy
  :log info ("vpn-setup: removed " . [:len $legacy] . " legacy main-table routes via " . $GW)
}

# --- 2. legacy address lists / scripts / schedulers -------------------------
:foreach l in=$LISTS do={
  :local e [/ip firewall address-list find where list=$l]
  :if ([:len $e] > 0) do={
    /ip firewall address-list remove $e
    :log info ("vpn-setup: cleared address-list " . $l . " (" . [:len $e] . " entries)")
  }
}
:foreach l in={"toVPN";"toVPN-Telegram";"vpn-test-list"} do={
  :local e [/ip firewall address-list find where list=$l]
  :if ([:len $e] > 0) do={
    /ip firewall address-list remove $e
    :log info ("vpn-setup: removed legacy address-list " . $l . " (" . [:len $e] . " entries)")
  }
}
:if ([:len [/system scheduler find where name="update-vpn-ips"]] > 0) do={
  /system scheduler remove [find where name="update-vpn-ips"]
  :log info "vpn-setup: removed legacy scheduler update-vpn-ips"
}
:if ([:len [/system script find where name="update-vpn-ips"]] > 0) do={
  /system script remove [find where name="update-vpn-ips"]
  :log info "vpn-setup: removed legacy script update-vpn-ips"
}
:local lf [/file find where name~"update-vpn-ips"]
:if ([:len $lf] > 0) do={ /file remove $lf }

# --- 3. remove the firewall rules created by earlier runs / probes -----------
:local n 0
:foreach r in=[/ip firewall mangle find where comment~"vpn-tunnel:"] do={ /ip firewall mangle remove $r; :set n ($n + 1) }
:foreach r in=[/ip firewall raw    find where comment~"vpn-tunnel:"] do={ /ip firewall raw    remove $r; :set n ($n + 1) }
:foreach r in=[/ip firewall filter find where comment~"vpn-tunnel:"] do={ /ip firewall filter remove $r; :set n ($n + 1) }
:foreach r in=[/ip firewall mangle find where dst-address-list="vpn-test-list"] do={ /ip firewall mangle remove $r; :set n ($n + 1) }
:foreach r in=[/ip firewall raw    find where dst-address-list="vpn-test-list"] do={ /ip firewall raw    remove $r; :set n ($n + 1) }
:if ($n > 0) do={ :log info ("vpn-setup: removed " . $n . " stale firewall rules") }

# --- 4. routing table + default route through the RaspberryPi ---------------
# NOTE: in RouterOS 7.23 'fib' is a flag of /routing table - "fib=yes" is a
# *syntax* error ("expected end of command"), the table is created with the
# bare keyword "fib". The table is recreated so that a table left behind by an
# earlier run/probe always ends up with the FIB flag set.
:local tblid [/routing table find where name=$TBL]
:if ([:len $tblid] > 0) do={
  :local rtsold [/ip route find where routing-table=$TBL]
  :if ([:len $rtsold] > 0) do={ /ip route remove $rtsold }
  :do {
    /routing table remove $tblid
  } on-error={
    :log warning ("vpn-setup: routing table " . $TBL . " is in use, keeping it")
  }
}
:do {
  /routing table add name=$TBL fib
  :log info ("vpn-setup: created routing table " . $TBL . " (fib)")
} on-error={
  :do {
    /routing table add name=$TBL
    :log info ("vpn-setup: created routing table " . $TBL)
  } on-error={
    :log error ("vpn-setup: cannot create routing table " . $TBL)
  }
}
:do {
  /ip route add dst-address=0.0.0.0/0 gateway=$GW routing-table=$TBL comment="vpn-tunnel: default via RaspberryPi"
} on-error={
  :log error ("vpn-setup: cannot add default route via " . $GW . " to table " . $TBL)
}

# --- 5. mangle: mark routing for LAN traffic to tunnel destinations ---------
/ip firewall mangle add chain=prerouting action=mark-routing new-routing-mark=$TBL passthrough=yes \
   src-address=$LAN dst-address-list=$DST comment="vpn-tunnel: route VPN destinations via RaspberryPi"

# --- 6. raw: no conntrack for this traffic ----------------------------------
# The RaspberryPi answers LAN clients directly (asymmetric path). Without
# 'notrack' the router treats the clients' ACKs as invalid and the rule
# 'forward drop invalid' breaks the connections.
/ip firewall raw add chain=prerouting action=notrack src-address=$LAN dst-address-list=$DST \
   comment="vpn-tunnel: notrack outbound to RaspberryPi"
/ip firewall raw add chain=prerouting action=notrack src-address-list=$DST dst-address=$LAN \
   comment="vpn-tunnel: notrack replies from RaspberryPi"

# --- 7. filter: accept untracked (notracked) forward traffic ----------------
:local fwd [/ip firewall filter find where chain="forward"]
:do {
  :local first [:pick $fwd 0]
  /ip firewall filter add chain=forward action=accept connection-state=established,related,untracked \
     comment="vpn-tunnel: accept established/related/untracked traffic" place-before=$first
} on-error={
  /ip firewall filter add chain=forward action=accept connection-state=established,related,untracked \
     comment="vpn-tunnel: accept established/related/untracked traffic"
  :log warning "vpn-setup: could not place the forward accept rule first"
}

# --- 8. scheduler for the daily IP list refresh -----------------------------
:if ([:len [/system scheduler find where name="vpn-ips-update"]] > 0) do={
  /system scheduler remove [find where name="vpn-ips-update"]
}
/system scheduler add name="vpn-ips-update" interval=1d start-time=04:30:00 \
   on-event="/system script run vpn-ips-update; /system script run vpn-ips-apply" \
   comment="vpn-tunnel: daily refresh of VPN destination IP lists" \
   policy=ftp,read,write,policy,test

# --- 9. frequent top-up for wildcard hostnames --------------------------------
# A wildcard entry ("*.3ds.modirum.com") cannot be pre-resolved: the router only
# learns such a name when a LAN client asks it (the answer then sits in the DNS
# cache). Between two daily refreshes a freshly used name would travel outside
# the tunnel, so this light job re-reads the cache every few minutes and adds
# what it finds. It only ever ADDS - dropping stale addresses is the job of the
# daily refresh, which rebuilds the lists from scratch (vpn-ips-apply).
:if ([:len [/system scheduler find where name="vpn-host-sync"]] > 0) do={
  /system scheduler remove [find where name="vpn-host-sync"]
}
/system scheduler add name="vpn-host-sync" interval=5m \
   on-event="/system script run vpn-host-sync" \
   comment="vpn-tunnel: add wildcard hostnames as soon as a client resolved them" \
   policy=ftp,read,write,policy,test

:log info "vpn-setup: done"
RSC

# ----------------------------------------------------------- vpn-ips-update.rsc
cat > "$WORK/vpn-ips-update.rsc" <<'RSC'
# vpn-ips-update - stage the VPN destination address lists (ROS 7)
# Managed by setup-mikrotik-routing.sh - do not edit on the router.
#
# Stage 1 of the refresh: everything is collected into the staging list
# 'vpn-stage'; the second script 'vpn-ips-apply' swaps it into the live lists.
# A failed fetch therefore never empties a list - the staged data is simply
# incomplete and the apply step keeps the previous contents (see README).
#
# Sources (GitHub, plain text maintained by ipverse, refreshed upstream):
#   YouTube   AS15169 (Google)  AS36040 (Google/YouTube)
#   Instagram AS32934 (Meta)
#   Telegram  AS62041  AS59930  AS44907  AS211157
#   LinkedIn  AS14413 (LinkedIn) + dynamic resolution of LinkedIn hostnames:
#             LinkedIn is served through Cloudflare anycast addresses
#             (104.18.x / 172.64.x) that are NOT announced in AS14413, so the
#             hostnames are resolved on the router and their /32 are added too.
#   Cardinal  client.cardinaltrusted.com (3-D Secure / CardinalCommerce) is
#             Cloudflare fronted as well - no ASN list covers it, so it is
#             resolved on the router in exactly the same way (list vpn-extra).
#   Modirum   *.3ds.modirum.com (the 3-D Secure ACS of Modirum MDpay). The zone
#             is NOT an open wildcard, and a router cannot enumerate a wildcard
#             at all, so two things are done (both into list vpn-extra):
#               - the ACS names that really exist are listed one by one
#                 (acs.3ds.modirum.com .. acs3.3ds.modirum.com, addresses
#                 .143-.146) and resolved like any other hostname;
#               - the entry "*.3ds.modirum.com" is a WILDCARD: it is never
#                 ':resolve'd (the pattern is not a name), it is filled from the
#                 router's DNS cache - i.e. from the names the clients of this
#                 LAN actually asked for. A new ACS name therefore enters the
#                 tunnel on its own; the frequent 'vpn-host-sync' job adds it
#                 within minutes instead of waiting for the next 04:30 refresh.
#   GuitarPro *.guitar-pro.eu (the player asset hosts of Guitar Pro). Same shape
#             as the Modirum zone: it is not a DNS wildcard either (a random name
#             is NXDOMAIN), and the names that do exist (player-assets, -staging,
#             -dev, assets-wp, assets-ps, msb-assets, msb-assets-dev,
#             msb-assets-staging) all resolve to the SAME Cloudflare anycast pair
#             (104.21.77.55 / 172.67.204.213) - so the production names are
#             listed explicitly below (that is what puts those two addresses into
#             vpn-dst on the very first request, before any client has warmed the
#             DNS cache) and "*.guitar-pro.eu" stays as the safety net for a name
#             that appears later.
#
:local STAGE "vpn-stage"
:local SRCS {"vpn-youtube|https://raw.githubusercontent.com/ipverse/asn-ip/master/as/15169/ipv4-aggregated.txt";
             "vpn-youtube|https://raw.githubusercontent.com/ipverse/asn-ip/master/as/36040/ipv4-aggregated.txt";
             "vpn-instagram|https://raw.githubusercontent.com/ipverse/asn-ip/master/as/32934/ipv4-aggregated.txt";
             "vpn-telegram|https://raw.githubusercontent.com/ipverse/asn-ip/master/as/62041/ipv4-aggregated.txt";
             "vpn-telegram|https://raw.githubusercontent.com/ipverse/asn-ip/master/as/59930/ipv4-aggregated.txt";
             "vpn-telegram|https://raw.githubusercontent.com/ipverse/asn-ip/master/as/44907/ipv4-aggregated.txt";
             "vpn-telegram|https://raw.githubusercontent.com/ipverse/asn-ip/master/as/211157/ipv4-aggregated.txt";
             "vpn-linkedin|https://raw.githubusercontent.com/ipverse/asn-ip/master/as/14413/ipv4-aggregated.txt"}
# Hostnames resolved on the router, written as "address-list|hostname" (the
# same '|' convention the sources above use): clients resolve them through this
# router's DNS server, and no ASN list covers them. A hostname starting with
# "*." is a wildcard entry - see the note about Modirum above.
:local HOSTS {"vpn-linkedin|linkedin.com";"vpn-linkedin|www.linkedin.com";"vpn-linkedin|api.linkedin.com";
              "vpn-linkedin|static.licdn.com";"vpn-linkedin|media.licdn.com";"vpn-linkedin|www.lnkd.in";
              "vpn-linkedin|lnkd.in";"vpn-linkedin|business.linkedin.com";
              "vpn-extra|client.cardinaltrusted.com";
              "vpn-extra|acs.3ds.modirum.com";"vpn-extra|acs1.3ds.modirum.com";
              "vpn-extra|acs2.3ds.modirum.com";"vpn-extra|acs3.3ds.modirum.com";
              "vpn-extra|*.3ds.modirum.com";
              "vpn-extra|player-assets.guitar-pro.eu";"vpn-extra|assets-wp.guitar-pro.eu";
              "vpn-extra|assets-ps.guitar-pro.eu";"vpn-extra|msb-assets.guitar-pro.eu";
              "vpn-extra|*.guitar-pro.eu"}
:local FN "vpn-dl.txt"
:local FAIL 0

:log info "vpn-ips-update: begin"

# --- staging list must start empty ------------------------------------------
:local st [/ip firewall address-list find where list=$STAGE]
:if ([:len $st] > 0) do={ /ip firewall address-list remove $st }

# --- fetch and parse every source -------------------------------------------
:foreach s in=$SRCS do={
  :local bar [:find $s "|"]
  :local lname [:pick $s 0 $bar]
  :local url   [:pick $s ($bar + 1) [:len $s]]
  :local ok 0
  :do {
    /tool fetch url=$url dst-path=$FN mode=https check-certificate=no
    :set ok 1
  } on-error={ :set FAIL ($FAIL + 1) }
  :if ($ok = 1) do={
    :delay 1s
    :local f [/file find where name=$FN]
    :if ([:len $f] > 0) do={
      :local txt [/file get [:pick $f 0] contents]
      :local added 0
      :while ([:len $txt] > 0) do={
        :local nl [:find $txt "\n"]
        :local line ""
        :if ($nl < 0) do={
          :set line $txt
          :set txt ""
        } else={
          :set line [:pick $txt 0 $nl]
          :set txt  [:pick $txt ($nl + 1) [:len $txt]]
        }
        :if ([:len $line] > 0) do={
          :if ([:pick $line ([:len $line] - 1) [:len $line]] = "\r") do={
            :set line [:pick $line 0 ([:len $line] - 1)]
          }
        }
        :if (([:len $line] > 0) and ([:find $line "#"] < 0) and ([:find $line ":"] < 0)) do={
          :do {
            /ip firewall address-list add list=$STAGE address=$line comment=$lname
            :set added ($added + 1)
          } on-error={ }
        }
      }
      /file remove [:pick $f 0]
      :log info ("vpn-ips-update: staged " . $added . " prefixes for " . $lname)
    }
  }
}

# --- hostnames: resolve them on the router and stage every address -----------
# ':resolve' returns only the FIRST A record. The router's DNS cache (the very
# same cache that answers the LAN clients) holds the whole answer set, and a
# client may connect to any of those addresses - so all of them have to end up
# in the tunnel: after the resolving step below the cache is scanned once and
# every A record whose name contains one of the hostnames is staged. This is
# also what covers the CNAME targets Cloudflare serves a zone from
# (<host>.cdn.cloudflare.net) - that is where the second anycast address of a
# host lives.
:foreach s in=$HOSTS do={
  :local bar [:find $s "|"]
  :local target [:pick $s 0 $bar]
  :local h      [:pick $s ($bar + 1) [:len $s]]
  :local ip ""
  :local ok 0
  :local attempt 0
  :if ([:find $h "*"] = 0) do={
    # A wildcard entry ("*.3ds.modirum.com") is a pattern, not a name - the only
    # thing ':resolve' can do with it is fail. Its addresses come from the DNS
    # cache pass below (that is where the clients' own lookups end up).
    :log info ("vpn-ips-update: " . $h . " is a wildcard - taken from the DNS cache")
  } else={
    # transient resolver failures happen on a busy router - retry a few times
    # instead of silently dropping that hostname from the list
    :while (($ok = 0) and ($attempt < 3)) do={
      :do {
        :set ip [:resolve $h]
        :set ok 1
      } on-error={
        :set attempt ($attempt + 1)
        :delay 2s
      }
    }
    :if ($ok = 0) do={
      :set FAIL ($FAIL + 1)
      :log warning ("vpn-ips-update: cannot resolve " . $h)
    } else={
      # log the successful resolution, then stage the /32 (an address that is
      # already staged - e.g. two hostnames behind one anycast IP - is skipped)
      :log info ("vpn-ips-update: resolved " . $h . " -> " . $ip)
      :do {
        /ip firewall address-list add list=$STAGE address=([:tostr $ip] . "/32") comment=$target
      } on-error={ }
    }
  }
}

:local seen 0
:foreach e in=[/ip dns cache find where type="A"] do={
  :local dn [/ip dns cache get $e name]
  :set seen ($seen + 1)
  :foreach s in=$HOSTS do={
    :local bar [:find $s "|"]
    :local target [:pick $s 0 $bar]
    :local h      [:pick $s ($bar + 1) [:len $s]]
    # "zone"   -> the cached name must CONTAIN it (this is also what catches the
    #             CNAME target <host>.cdn.cloudflare.net and any other alias)
    # "*.zone" -> the cached name must END with ".zone"; a wildcard entry is
    #             discovered here and nowhere else
    :local hit 0
    :if ([:find $h "*"] = 0) do={
      :local zone [:pick $h 1 [:len $h]]
      :local ldn [:len $dn]
      :local lz  [:len $zone]
      :if (($ldn > $lz) and ([:pick $dn ($ldn - $lz) $ldn] = $zone)) do={ :set hit 1 }
    } else={
      :if ([:find $dn $h] >= 0) do={ :set hit 1 }
    }
    :if ($hit = 1) do={
      :do {
        /ip firewall address-list add list=$STAGE address=([/ip dns cache get $e data] . "/32") comment=$target
      } on-error={ }
    }
  }
}
:log info ("vpn-ips-update: DNS cache scanned (" . $seen . " A records)")

# --- summary -----------------------------------------------------------------
# The staged data is NOT applied here: swapping it into the live lists is done by
# the second script 'vpn-ips-apply'. A script started over the REST API is killed
# by the router after 60 s ('Session closed'), and the whole refresh does not fit
# into that budget on this box - hence the two stages.
:local total [:len [/ip firewall address-list find where list=$STAGE]]
:log info ("vpn-ips-update: staged " . $total . " entries, failed sources: " . $FAIL)
:log info "vpn-ips-update: done"
RSC

# ------------------------------------------------------------ vpn-ips-apply.rsc
cat > "$WORK/vpn-ips-apply.rsc" <<'RSC'
# vpn-ips-apply - swap the staged list (vpn-stage) into the live address lists.
# Managed by setup-mikrotik-routing.sh - do not edit on the router.
#
# Second stage of the IP list refresh; vpn-ips-update fills the staging list, this
# script applies it. The two are separate scripts because a script started over
# the REST API is terminated after 60 s ('Session closed') - see README.
#
# Only the entries we own (comment "AUTO:...") are replaced, so addresses added
# by hand survive. Nothing staged (e.g. the fetch failed) leaves the lists as is.
:local STAGE "vpn-stage"
:local DST   "vpn-dst"

:log info "vpn-ips-apply: begin"

:local staged [/ip firewall address-list find where list=$STAGE]
:if ([:len $staged] = 0) do={
  :log error "vpn-ips-apply: nothing staged, keeping the existing lists"
} else={
  :foreach l in={"vpn-youtube";"vpn-instagram";"vpn-telegram";"vpn-linkedin";"vpn-extra"} do={
    :local new [/ip firewall address-list find where list=$STAGE and comment=$l]
    :if ([:len $new] > 0) do={
      # replace our own previous entries; entries added by hand are kept
      :local old [/ip firewall address-list find where list=$l and comment~"AUTO:"]
      :if ([:len $old] > 0) do={ /ip firewall address-list remove $old }
      # 'add' fails with "already have such entry" if the address is already in
      # the list under another comment (e.g. a manual entry) - skip those.
      :local dup 0
      :foreach e in=$new do={
        :local a [/ip firewall address-list get $e address]
        :do {
          /ip firewall address-list add list=$l address=$a comment=("AUTO:" . $l)
        } on-error={ :set dup ($dup + 1) }
      }
      :local now [:len [/ip firewall address-list find where list=$l]]
      :log info ("vpn-ips-apply: " . $l . " = " . $now . " entries (" . [:len $new] . " staged, " . $dup . " duplicate(s) skipped)")
    }
  }
  # union list used by the mangle/raw rules
  :local tot [:len $staged]
  :local olddst [/ip firewall address-list find where list=$DST and comment~"AUTO:"]
  :if ([:len $olddst] > 0) do={ /ip firewall address-list remove $olddst }
  :local dupd 0
  :foreach e in=$staged do={
    :local a [/ip firewall address-list get $e address]
    :do {
      /ip firewall address-list add list=$DST address=$a comment="AUTO:vpn-dst"
    } on-error={ :set dupd ($dupd + 1) }
  }
  :local nowdst [:len [/ip firewall address-list find where list=$DST]]
  /ip firewall address-list remove $staged
  :log info ("vpn-ips-apply: " . $DST . " = " . $nowdst . " entries (staged " . $tot . ", duplicates " . $dupd . ")")
}

:log info "vpn-ips-apply: done"
RSC

# ----------------------------------------------------------- vpn-host-sync.rsc
cat > "$WORK/vpn-host-sync.rsc" <<'RSC'
# vpn-host-sync - add wildcard hostnames from the DNS cache to the live lists.
# Managed by setup-mikrotik-routing.sh - do not edit on the router.
#
# Why this exists: a wildcard entry such as "*.3ds.modirum.com" cannot be
# resolved, and a router cannot enumerate a wildcard. The only place where a
# name of such a zone shows up is the router's DNS cache, and it lands there
# when a client of this LAN asks for it - so that is where the name is found.
#
# The daily refresh (vpn-ips-update + vpn-ips-apply) reads the cache as well,
# but it runs at 04:30 only: a name used earlier in the day would keep leaving
# the LAN untunnelled until then. This script is scheduled every few minutes
# (SYNC_INTERVAL in .env) so a new ACS/3DS name takes effect almost at once.
# It only ever ADDS - pruning stale addresses is left to the daily refresh,
# which rebuilds the lists from scratch.
#
# Entries carry the usual "AUTO:<list>" comment, so an address added by hand is
# never touched and the daily rebuild still recognises the entries as its own.
:local WILD {"vpn-extra|*.3ds.modirum.com";"vpn-extra|*.guitar-pro.eu"}
:local DST  "vpn-dst"

:local added 0
:foreach s in=$WILD do={
  :local bar  [:find $s "|"]
  :local list [:pick $s 0 $bar]
  :local zone [:pick $s ($bar + 1) [:len $s]]
  # "*.zone" -> ".zone": the leading '*' goes away, the rest is matched as a
  # suffix of a cached name below. (A trailing '#' comment is a syntax error in
  # RouterOS - it only accepts a whole-line comment - hence the separate line.)
  :set zone [:pick $zone 1 [:len $zone]]
  :foreach e in=[/ip dns cache find where type="A"] do={
    :local dn  [/ip dns cache get $e name]
    :local ldn [:len $dn]
    :local lz  [:len $zone]
    :if (($ldn > $lz) and ([:pick $dn ($ldn - $lz) $ldn] = $zone)) do={
      :local ipa [/ip dns cache get $e data]
      # RouterOS stores a /32 entry without the mask ("10.0.0.1", not
      # "10.0.0.1/32"), so both spellings are probed before adding - otherwise
      # every run would try to add an entry that is already there (the add would
      # fail silently and the log would claim an addition that never happened).
      :local have [:len [/ip firewall address-list find where list=$list and address=$ipa]]
      :if ($have = 0) do={
        :set have [:len [/ip firewall address-list find where list=$list and address=($ipa . "/32")]]
      }
      :if ($have = 0) do={
        :do { /ip firewall address-list add list=$list address=($ipa . "/32") comment=("AUTO:" . $list) } on-error={ }
        :do { /ip firewall address-list add list=$DST  address=($ipa . "/32") comment=("AUTO:" . $DST)  } on-error={ }
        :set added ($added + 1)
        :log info ("vpn-host-sync: " . $list . " + " . $ipa . " (" . $dn . ")")
      }
    }
  }
}
:if ($added > 0) do={ :log info ("vpn-host-sync: " . $added . " address(es) added") }
RSC

# ------------------------------------------------------------------ parameters
# The RouterOS sources embedded above carry their own copies of the parameters
# (":local LAN", ":local GW", ..., "start-time="). Propagate the values that are
# actually in effect - i.e. what .env provided - into the generated files, so an
# override in .env really reaches the router.
sync_params() { # sync_params RSCFILE...
  sed -i \
    -e "s|^\(:local LAN[[:space:]]*\)\".*\"|\1\"$LAN_SUBNET\"|" \
    -e "s|^\(:local GW[[:space:]]*\)\".*\"|\1\"$TUNNEL_GW\"|" \
    -e "s|^\(:local TBL[[:space:]]*\)\".*\"|\1\"$TABLE\"|" \
    -e "s|^\(:local DST[[:space:]]*\)\".*\"|\1\"$DST_LIST\"|" \
    -e "s|^\(:local STAGE[[:space:]]*\)\".*\"|\1\"$STAGE_LIST\"|" \
    -e "s|vpn-dst|$DST_LIST|g" \
    -e "s|vpn-stage|$STAGE_LIST|g" \
    -e "s|routing-table=\"vpn\"|routing-table=\"$TABLE\"|g" \
    -e "s|name=\"vpn\"|name=\"$TABLE\"|g" \
    -e "s|start-time=[0-9][0-9:]*|start-time=$SCHED_TIME|" \
    -e "s|interval=5m|interval=$SYNC_INTERVAL|g" \
    "$@"
}
sync_params "$WORK/vpn-setup.rsc" "$WORK/vpn-ips-update.rsc" "$WORK/vpn-ips-apply.rsc" "$WORK/vpn-host-sync.rsc"

# =============================================================================
#  Reporting helpers
# =============================================================================
show_objects() {
  hdr "Routing"
  echo "-- /routing table --"
  api_get "/routing/table" | py 'import sys,json
for x in json.load(sys.stdin): print("   ",x.get("name"),"fib="+str(x.get("fib")))'
  echo "-- default route in table $TABLE --"
  api_get "/ip/route?routing-table=$TABLE" | py 'import sys,json
for x in json.load(sys.stdin):
    if x.get("dst-address")=="0.0.0.0/0": print("   ",x.get("dst-address"),"via",x.get("gateway"),"active="+str(x.get("active")))'
  echo "-- routes in main table via $TUNNEL_GW (must be 0) --"
  api_get "/ip/route?routing-table=main" | TAG="$TUNNEL_GW" py 'import sys,json,os
g=os.environ["TAG"]; d=[x for x in json.load(sys.stdin) if x.get("gateway")==g]
print("   ",len(d),"route(s)")
for x in d[:5]: print("      ",x.get("dst-address"))'

  hdr "Firewall rules tagged '$TAG'"
  for p in mangle raw filter; do
    echo "-- $p --"
    api_get "/ip/firewall/$p" | python3 -c 'import sys,json
tag=sys.argv[1]
for i,x in enumerate(json.load(sys.stdin)):
    c=x.get("comment","")
    if tag in c: print("   ",i,x.get(".id"),x.get("chain"),x.get("action"),x.get("new-routing-mark") or "",c)' "$TAG"
  done

  hdr "Scripts and scheduler"
  api_get "/system/script" | py 'import sys,json
for x in json.load(sys.stdin):
    n=x.get("name","")
    if n.startswith("vpn-") or n.startswith("update-vpn"):
        print("   ",n,"runs="+str(x.get("run-count")),"src-bytes="+str(len(x.get("source",""))))'
  api_get "/system/scheduler" | py 'import sys,json
for x in json.load(sys.stdin):
    if "vpn" in x.get("name",""):
        print("   ",x.get("name"),"start="+str(x.get("start-time")),"interval="+str(x.get("interval")),"event="+str(x.get("on-event")))'
  echo "-- leftover vpn files on the router --"
  api_get "/file" | py 'import sys,json
d=[x for x in json.load(sys.stdin) if "vpn" in str(x.get("name",""))]
print("   ",len(d),"file(s)",[x.get("name") for x in d])'
}

show_lists() {
  hdr "Address lists"
  for l in vpn-dst vpn-youtube vpn-instagram vpn-telegram vpn-linkedin vpn-extra vpn-stage toVPN toVPN-Telegram vpn-test-list; do
    printf '   %-16s %s\n' "$l" "$(list_size "$l")"
  done
}

show_log_tail() {
  hdr "Router log (vpn-*)"
  show_log "vpn-"
}

# =============================================================================
#  Acceptance tests (curl from this host)
# =============================================================================
load_dst() {
  api_get "/ip/firewall/address-list?list=$DST_LIST" \
    | py 'import sys,json;print("\n".join(x["address"] for x in json.load(sys.stdin)))' > "$WORK/vpn-dst.txt"
}

ip_in_dst() { # ip_in_dst IP -> yes/no (is IP covered by the vpn-dst address list?)
  python3 - "$1" "$WORK/vpn-dst.txt" <<'PY'
import sys, ipaddress
ip = ipaddress.ip_address(sys.argv[1])
nets = []
for line in open(sys.argv[2], encoding='utf-8'):
    line = line.strip()
    if line:
        nets.append(ipaddress.ip_network(line, strict=False))
print("yes" if any(ip in n for n in nets) else "no")
PY
}

run_test() { # run_test NAME URL MARKER MIN_SIZE [ACCEPTED_HTTP_CODES]
  # ACCEPTED_HTTP_CODES defaults to 200. A destination that legitimately answers
  # with a non-200 code lists its codes here (client.cardinaltrusted.com is
  # behind Cloudflare and rejects a plain GET with 403 - it is the tunnel
  # routing, not the status code, that this check is about).
  local name="$1" url="$2" marker="$3" min="$4" codes="${5:-200}"
  local body="$WORK/test-$name.body" out code size ip tun="" mrk="" verdict verdicts=""
  out=$(curl -s -o "$body" --max-time 40 -H 'Connection: close' \
        -A 'Mozilla/5.0 (Windows NT 10.0; Win64; x64)' \
        -w '%{http_code} %{size_download} %{remote_ip}' "$url" 2>/dev/null)
  code=$(echo "$out" | awk '{print $1}')
  size=$(echo "$out" | awk '{print $2}')
  ip=$(echo "$out" | awk '{print $3}')
  code="${code:-000}"; size="${size:-0}"

  case " $codes " in
    *" $code "*) ;;
    *) verdicts="$verdicts http-$code" ;;
  esac
  [ "$size" -ge "$min" ] || verdicts="$verdicts size<$min"
  if [ -n "$marker" ]; then
    if grep -qi -- "$marker" "$body" 2>/dev/null; then mrk="marker ok"; else mrk="marker MISSING"; verdicts="$verdicts marker"; fi
  fi
  if [ -n "$ip" ] && [ "$ip" != "0.0.0.0" ]; then
    if [ "$(ip_in_dst "$ip")" = "yes" ]; then tun="in vpn-dst"; else tun="NOT in vpn-dst"; verdicts="$verdicts not-tunnelled"; fi
  else
    tun="no remote ip"; verdicts="$verdicts no-ip"
  fi
  if [ -z "$verdicts" ]; then verdict="PASS"; else verdict="FAIL"; fi
  printf '   %-4s %-52s %-4s %8s B  %-15s %-14s %s%s\n' \
         "$verdict" "$url" "$code" "$size" "$ip" "$tun" "$mrk" "${verdicts:+ [$verdicts]}"
  [ "$verdict" = "PASS" ]
}

main_test() {
  local fails=0
  load_dst
  hdr "Tunnel destination list"
  printf '   vpn-dst entries: %s\n' "$(list_size "$DST_LIST")"
  hdr "Acceptance tests (https from this host)"
  run_test youtube     "https://www.youtube.com/"                          youtube   20000 || fails=$((fails+1))
  run_test googlevideo "https://redirector.googlevideo.com/report_mapping" ""        100   || fails=$((fails+1))
  run_test instagram   "https://www.instagram.com/"                        instagram 20000 || fails=$((fails+1))
  run_test cdninstagram "https://static.cdninstagram.com/robots.txt"       ""        100   || fails=$((fails+1))
  # LinkedIn's front page answers a non-browser client with Cloudflare's bot
  # challenge ("Just a moment...", 403 + 5 kB), so the check uses a public legal
  # page: it is served normally (200, ~180 kB) and still proves the tunnel.
  run_test linkedin    "https://www.linkedin.com/legal/user-agreement"     linkedin  20000 || fails=$((fails+1))
  run_test telegram    "https://telegram.org/"                             telegram  5000  || fails=$((fails+1))
  run_test tme         "https://t.me/telegram"                             telegram  2000  || fails=$((fails+1))
  run_test cardinal    "https://client.cardinaltrusted.com/"               ""        100 "200 403" || fails=$((fails+1))
  # Modirum 3DS ACS: a bare GET of "/" is answered with a stream reset by the ACS
  # (that is what the 3DS flow posts to), but robots.txt is served normally - and
  # the same request is blocked on the direct path, so this is the tunnel's proof.
  run_test modirum     "https://acs.3ds.modirum.com/robots.txt"             "User-agent" 10 || fails=$((fails+1))
  # Guitar Pro CDN (Guitar Pro player assets). The hosts answer 404 on "/" -
  # they are asset buckets, not sites - so the robots.txt of the WordPress asset
  # host is used, it is served with a plain 200. Every *.guitar-pro.eu name sits
  # behind the same Cloudflare pair, so this covers player-assets as well.
  run_test guitarpro   "https://assets-wp.guitar-pro.eu/robots.txt"         "User-agent" 10 || fails=$((fails+1))
  echo
  if [ "$fails" -eq 0 ]; then
    c_ok "all acceptance tests PASSED"
  else
    c_err "$fails acceptance test(s) FAILED"
  fi
  return "$fails"
}


# =============================================================================
#  Modes
# =============================================================================
preflight() {
  hdr "Preflight"
  local res
  show_env
  res="$(api_get "/system/resource")"
  if ! echo "$res" | python3 -c 'import sys,json;d=json.load(sys.stdin);print("   router:",d.get("board-name"),"| RouterOS",d.get("version"),"| uptime",d.get("uptime"))' 2>/dev/null; then
    c_err "cannot talk to the RouterOS REST API at $REST - check MT_HOST/MT_USER/MT_PASS in $ENV_FILE"
    exit 1
  fi
  if command -v ping >/dev/null 2>&1; then
    if ping -c1 -W2 "$TUNNEL_GW" >/dev/null 2>&1; then
      echo "   tunnel gateway $TUNNEL_GW reachable"
    else
      c_warn "tunnel gateway $TUNNEL_GW does not answer ping (continuing)"
    fi
  fi
}

main_setup() {
  preflight
  hdr "Push RouterOS scripts"
  push_script "$UPDATE_SCRIPT" "$WORK/vpn-ips-update.rsc"
  push_script "$APPLY_SCRIPT"  "$WORK/vpn-ips-apply.rsc"
  push_script "$SYNC_SCRIPT"   "$WORK/vpn-host-sync.rsc"
  push_script "$SETUP_SCRIPT"  "$WORK/vpn-setup.rsc"
  hdr "Apply configuration ($SETUP_SCRIPT)"
  run_script "$SETUP_SCRIPT" || { c_err "configuration NOT applied - see the error above"; return 1; }
  echo "   $SETUP_SCRIPT finished"
  main_update
}

main_update() {
  # Two REST runs on purpose: the router kills a script started over the REST API
  # after 60 s (it answers 'Session closed' and the script is gone), and the whole
  # refresh does not fit into that budget on this box. Each stage stays well below.
  hdr "Refresh IP lists ($UPDATE_SCRIPT)"
  local t0=$SECONDS
  push_script "$UPDATE_SCRIPT" "$WORK/vpn-ips-update.rsc"
  run_script "$UPDATE_SCRIPT" || {
    c_err "IP lists NOT staged - see the error above"
    # The staging list is filled and applied as one unit, so the live lists keep
    # whatever they had before - unless this run came from --setup, which clears
    # them first. A transient API abort ('interrupted') is enough for that, and the
    # fix is simply to run the refresh again.
    c_warn "if this followed --setup the lists are empty now - run --update again"
    return 1
  }
  echo "   stage 1/2 $UPDATE_SCRIPT finished in $((SECONDS - t0))s"
  local t1=$SECONDS
  push_script "$APPLY_SCRIPT"  "$WORK/vpn-ips-apply.rsc"
  run_script "$APPLY_SCRIPT"  || { c_err "staged IP lists NOT applied - see the error above"; return 1; }
  echo "   stage 2/2 $APPLY_SCRIPT finished in $((SECONDS - t1))s"
  # Wildcard hostnames (*.3ds.modirum.com) live in the router's DNS cache: this
  # is a light top-up that normally finds nothing right after a refresh. It is
  # best effort - the lists themselves are already up to date at this point.
  local t2=$SECONDS
  push_script "$SYNC_SCRIPT"   "$WORK/vpn-host-sync.rsc"
  if run_script "$SYNC_SCRIPT"; then
    echo "   $SYNC_SCRIPT finished in $((SECONDS - t2))s"
  else
    c_warn "wildcard hostnames NOT synced (the IP lists themselves are up to date)"
  fi
  show_lists
  show_log_tail
}

show_env() { # show which .env/parameters are in effect (no network calls)
  if [ "$ENV_FOUND" = yes ]; then
    echo "   env file: $ENV_FILE"
  else
    c_warn "   env file: $ENV_FILE not found - using built-in defaults (see .env.example)"
  fi
  echo "   settings: $REST (user $MT_USER, password ***) | LAN $LAN_SUBNET | tunnel gw $TUNNEL_GW"
  echo "             table $TABLE | list $DST_LIST | staging $STAGE_LIST | refresh $SCHED_TIME"
}

main_verify() {
  hdr "Environment"
  show_env
  show_objects
  show_lists
  show_log_tail
}

main_cleanup() {
  hdr "Cleanup"
  cat > "$WORK/vpn-cleanup.rsc" <<'RSC'
# vpn-cleanup - remove every object created by setup-mikrotik-routing.sh
:log info "vpn-cleanup: begin"
:local n 0
:foreach r in=[/ip firewall mangle find where comment~"vpn-tunnel:"] do={ /ip firewall mangle remove $r; :set n ($n + 1) }
:foreach r in=[/ip firewall raw    find where comment~"vpn-tunnel:"] do={ /ip firewall raw    remove $r; :set n ($n + 1) }
:foreach r in=[/ip firewall filter find where comment~"vpn-tunnel:"] do={ /ip firewall filter remove $r; :set n ($n + 1) }
:log info ("vpn-cleanup: removed " . $n . " firewall rules")
:foreach l in={"vpn-stage";"vpn-dst";"vpn-youtube";"vpn-instagram";"vpn-telegram";"vpn-linkedin";"vpn-extra";"toVPN";"toVPN-Telegram";"vpn-test-list";"p2-stage";"p3-list";"p3rest"} do={
  :local e [/ip firewall address-list find where list=$l]
  :if ([:len $e] > 0) do={
    /ip firewall address-list remove $e
    :log info ("vpn-cleanup: removed list " . $l . " (" . [:len $e] . " entries)")
  }
}
:local rts [/ip route find where routing-table="vpn"]
:if ([:len $rts] > 0) do={ /ip route remove $rts }
:if ([:len [/routing table find where name="vpn"]] > 0) do={ /routing table remove [find where name="vpn"] }
:if ([:len [/system scheduler find where name="vpn-ips-update"]] > 0) do={ /system scheduler remove [find where name="vpn-ips-update"] }
:if ([:len [/system scheduler find where name="vpn-host-sync"]] > 0) do={ /system scheduler remove [find where name="vpn-host-sync"] }
:local fl [/file find where name~"vpn-"]
:if ([:len $fl] > 0) do={ /file remove $fl }
:log info "vpn-cleanup: done"
RSC
  sync_params "$WORK/vpn-cleanup.rsc"   # honour .env overrides (table/lists) here as well
  push_script "vpn-cleanup" "$WORK/vpn-cleanup.rsc"
  run_script "vpn-cleanup"
  echo "   router objects removed"
  local n id
  for n in "$UPDATE_SCRIPT" "$APPLY_SCRIPT" "$SYNC_SCRIPT" "$SETUP_SCRIPT" "vpn-cleanup"; do
    id="$(script_id "$n")"
    [ -n "$id" ] && { api_del "/system/script/$id" >/dev/null; echo "   RouterOS script '$n' deleted"; }
  done
  show_objects
}

print_rsc() {
  echo "########## vpn-setup (RouterOS) ##########"
  tr -d '\r' < "$WORK/vpn-setup.rsc"
  echo
  echo "########## vpn-ips-update (RouterOS) ##########"
  tr -d '\r' < "$WORK/vpn-ips-update.rsc"
  echo
  echo "########## vpn-ips-apply (RouterOS) ##########"
  tr -d '\r' < "$WORK/vpn-ips-apply.rsc"
  echo
  echo "########## vpn-host-sync (RouterOS) ##########"
  tr -d '\r' < "$WORK/vpn-host-sync.rsc"
}

usage() {
  # print the block between the "Usage" and "--- end of usage" markers in the header
  sed -n '/^# Usage$/,/^# --- end of usage$/p' "$0" \
    | sed -e 's/^# \{0,1\}//' -e '/^--- end of usage$/d'
}

case "${1:---setup}" in
  --setup|--all)          require_credentials; main_setup || exit 1; show_objects; main_test ;;
  --update|--update-only) require_credentials; main_update || exit 1 ;;
  --verify)               require_credentials; main_verify ;;
  --test)                 require_credentials; main_test ;;
  --cleanup)              require_credentials; main_cleanup ;;
  --print-rsc)            print_rsc ;;
  -h|--help|help)         usage ;;
  *) c_err "unknown option: $1"; usage; exit 2 ;;
esac
exit $?
