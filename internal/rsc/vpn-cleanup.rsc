# vpn-cleanup - remove every object created by mikrotik-routing
:log info "vpn-cleanup: begin"
:local n 0
:foreach r in=[/ip firewall mangle find where comment~"vpn-tunnel:"] do={ /ip firewall mangle remove $r; :set n ($n + 1) }
:foreach r in=[/ip firewall raw    find where comment~"vpn-tunnel:"] do={ /ip firewall raw    remove $r; :set n ($n + 1) }
:foreach r in=[/ip firewall filter find where comment~"vpn-tunnel:"] do={ /ip firewall filter remove $r; :set n ($n + 1) }
:log info ("vpn-cleanup: removed " . $n . " firewall rules")
:foreach l in={{CLEANUP_LISTS}} do={
  :local e [/ip firewall address-list find where list=$l]
  :if ([:len $e] > 0) do={
    /ip firewall address-list remove $e
    :log info ("vpn-cleanup: removed list " . $l . " (" . [:len $e] . " entries)")
  }
}
# Entries of lists that existed only in an older routing.yml (a service removed
# from the configuration) carry the same AUTO: comment - remove them too, so a
# cleanup never leaves managed data behind.
:local stale [/ip firewall address-list find where comment~"AUTO:"]
:if ([:len $stale] > 0) do={
  /ip firewall address-list remove $stale
  :log info ("vpn-cleanup: removed " . [:len $stale] . " stale AUTO entries of lists not in routing.yml")
}
:local rts [/ip route find where routing-table="vpn"]
:if ([:len $rts] > 0) do={ /ip route remove $rts }
:if ([:len [/routing table find where name="vpn"]] > 0) do={ /routing table remove [find where name="vpn"] }
:if ([:len [/system scheduler find where name="vpn-ips-update"]] > 0) do={ /system scheduler remove [find where name="vpn-ips-update"] }
:if ([:len [/system scheduler find where name="vpn-host-sync"]] > 0) do={ /system scheduler remove [find where name="vpn-host-sync"] }
:local fl [/file find where name~"vpn-"]
:if ([:len $fl] > 0) do={ /file remove $fl }
:log info "vpn-cleanup: done"
