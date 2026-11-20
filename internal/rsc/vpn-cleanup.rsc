# vpn-cleanup - remove every object created by mikrotik-routing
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
