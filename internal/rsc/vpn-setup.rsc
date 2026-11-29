# vpn-setup - idempotent MikroTik configuration for tunnel routing (ROS 7)
# Managed by mikrotik-routing - do not edit on the router.
:local LAN "192.168.88.0/24"
:local GW  "192.168.88.186"
:local TBL "vpn"
:local DST "vpn-dst"
:local LISTS {{LISTS}}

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
# Entries of lists that routing.yml no longer defines (a service removed from the
# configuration, a renamed list) are ours as well: the managed lists above are
# already empty, so everything left with an AUTO: comment is stale.
:local stale [/ip firewall address-list find where comment~"AUTO:"]
:if ([:len $stale] > 0) do={
  /ip firewall address-list remove $stale
  :log info ("vpn-setup: removed " . [:len $stale] . " stale AUTO entries of lists not in routing.yml")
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
   on-event="/system script run vpn-ips-update; /system script run vpn-ips-apply; /system script run vpn-dst-build" \
   comment="vpn-tunnel: daily refresh of VPN destination IP lists" \
   policy=ftp,read,write,policy,test

# --- 9. frequent top-up for wildcard hostnames --------------------------------
# A wildcard entry ("*.example.com") cannot be pre-resolved: the router only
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
