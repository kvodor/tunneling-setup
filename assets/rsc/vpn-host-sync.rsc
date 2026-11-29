# vpn-host-sync - add wildcard hostnames from the DNS cache to the live lists.
# Managed by mikrotik-routing - do not edit on the router.
#
# Why this exists: a wildcard entry such as "*.example.com" cannot be
# resolved, and a router cannot enumerate a wildcard. The only place where a
# name of such a zone shows up is the router's DNS cache, and it lands there
# when a client of this LAN asks for it - so that is where the name is found.
#
# The daily refresh (vpn-ips-update + vpn-ips-apply) reads the cache as well,
# but it runs at 04:30 only: a name used earlier in the day would keep leaving
# the LAN untunnelled until then. This script is scheduled every few minutes
# (SYNC_INTERVAL in .env) so a new name of a wildcard zone takes effect almost
# at once. It only ever ADDS - pruning stale addresses is left to the daily
# refresh, which rebuilds the lists from scratch.
#
# Entries carry the usual "AUTO:<list>" comment, so an address added by hand is
# never touched and the daily rebuild still recognises the entries as its own.
# The WILD list is filled from routing.yml (services[].wildcards).
:local WILD {{WILD}}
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
