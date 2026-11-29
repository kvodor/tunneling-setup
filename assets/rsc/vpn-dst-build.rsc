# vpn-dst-build - rebuild the union address list read by the mangle/raw rules.
# Managed by mikrotik-routing - do not edit on the router.
#
# Third stage of the IP list refresh: vpn-ips-update stages the lists,
# vpn-ips-apply rebuilds them, this script copies the entries we own
# ("AUTO:<list>") into 'vpn-dst'. It is a separate script because a script
# started over the REST API is killed after 60 s - rebuilding the service lists
# and the union list in one go no longer fits into that budget on this router.
#
# The union list is always derived from the service lists, never from the
# staging: an address that left routing.yml is not in any service list any more,
# so it cannot survive here either. Entries somebody added to vpn-dst by hand
# keep their comment and are left alone.
:local DST   "vpn-dst"
:local LISTS {{APPLY_LISTS}}

:log info "vpn-dst-build: begin"

:local old [/ip firewall address-list find where list=$DST and comment~"AUTO:"]
:if ([:len $old] > 0) do={ /ip firewall address-list remove $old }

:local tot 0
:local dup 0
:foreach l in=$LISTS do={
  :local tag ("AUTO:" . $l)
  :foreach e in=[/ip firewall address-list find where list=$l and comment=$tag] do={
    :do {
      /ip firewall address-list add list=$DST address=[/ip firewall address-list get $e address] comment="AUTO:vpn-dst"
      :set tot ($tot + 1)
    } on-error={ :set dup ($dup + 1) }
  }
}

:local now [:len [/ip firewall address-list find where list=$DST]]
:log info ("vpn-dst-build: " . $DST . " = " . $now . " entries (" . $tot . " added, " . $dup . " duplicate(s) skipped)")
:log info "vpn-dst-build: done"
