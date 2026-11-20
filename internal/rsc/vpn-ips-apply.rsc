# vpn-ips-apply - swap the staged list (vpn-stage) into the live address lists.
# Managed by mikrotik-routing - do not edit on the router.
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
