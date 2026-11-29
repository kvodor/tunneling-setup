# vpn-ips-apply - swap the staged list (vpn-stage) into the live address lists.
# Managed by mikrotik-routing - do not edit on the router.
#
# Second stage of the IP list refresh; vpn-ips-update fills the staging list, this
# script applies it, and vpn-dst-build then rebuilds the union list. The stages are
# separate scripts because a script started over the REST API is terminated after
# 60 s ('Session closed') - see README.
#
# routing.yml is the only source of truth. vpn-ips-update stages every list that
# refreshed completely (a list that lost a fetch or a resolve is dropped from the
# staging), so
#   * a list with staged entries is rebuilt from scratch here - an address that no
#     longer comes out of the configuration disappears from the tunnel;
#   * a list without staged entries keeps its previous contents untouched.
# Only the entries we own (comment "AUTO:...") are replaced, so addresses added
# by hand survive. Entries we own in a list that routing.yml no longer defines
# (a removed service or a renamed list) are removed as well; the union list is
# derived from the service lists by the next stage, so it cannot keep a removed
# address either.
:local STAGE "vpn-stage"
:local DST   "vpn-dst"
:local LISTS {{APPLY_LISTS}}

:log info "vpn-ips-apply: begin"

:local staged [/ip firewall address-list find where list=$STAGE]
:if ([:len $staged] = 0) do={
  :log error "vpn-ips-apply: nothing staged, keeping the existing lists"
} else={
  # --- 1. rebuild every list that was staged ---------------------------------
  # expected counts the entries we own after this step: every one of them carries
  # the comment "AUTO:<list>", which step 2 uses as a cheap orphan check.
  :local expected 0
  :foreach l in=$LISTS do={
    :local tag ("AUTO:" . $l)
    :local new [/ip firewall address-list find where list=$STAGE and comment=$l]
    :if ([:len $new] > 0) do={
      # replace our own previous entries; entries added by hand are kept.
      # 'add' fails with "already have such entry" if the address is already in
      # the list under another comment (e.g. a manual entry) - skip those.
      # (A per-address 'find where address=...' would cost about a second per
      # call on this router - the failed 'add' is the cheap duplicate check.)
      :local old [/ip firewall address-list find where list=$l and comment=$tag]
      :if ([:len $old] > 0) do={ /ip firewall address-list remove $old }
      :local dup 0
      :foreach e in=$new do={
        :do {
          /ip firewall address-list add list=$l address=[/ip firewall address-list get $e address] comment=$tag
        } on-error={ :set dup ($dup + 1) }
      }
      :set expected ($expected + [:len $new] - $dup)
      :local now [:len [/ip firewall address-list find where list=$l]]
      :log info ("vpn-ips-apply: " . $l . " = " . $now . " entries (" . [:len $new] . " staged, " . $dup . " duplicate(s) skipped)")
    } else={
      # incomplete staging (the list was dropped in stage 1) or a resource removed
      # from routing.yml - nothing to do, the previous contents stay
      :local kept [:len [/ip firewall address-list find where list=$l and comment=$tag]]
      :set expected ($expected + $kept)
      :log info ("vpn-ips-apply: " . $l . " = " . $kept . " entries (nothing staged, list kept)")
    }
  }

  # --- 2. drop entries of lists routing.yml no longer defines ----------------
  # Reading the list name of every entry is expensive on this router (a 'get' per
  # entry made this step take 15 s), so it only happens when the counts show that
  # something we own does not belong to a configured list or to the union list.
  :local allauto [:len [/ip firewall address-list find where comment~"AUTO:"]]
  :local dstauto [:len [/ip firewall address-list find where list=$DST and comment~"AUTO:"]]
  :if ($allauto > ($expected + $dstauto)) do={
    :local KNOWN {"-"="-"}
    :foreach l in=$LISTS do={ :set ($KNOWN->$l) "1" }
    :local orphan 0
    :local orphanlists ";"
    :foreach e in=[/ip firewall address-list find where comment~"AUTO:"] do={
      :local ol [/ip firewall address-list get $e list]
      :if (($ol != $DST) and ([:typeof ($KNOWN->$ol)] = "nothing")) do={
        :do { /ip firewall address-list remove $e } on-error={ }
        :set orphan ($orphan + 1)
        :if ([:find $orphanlists (";" . $ol . ";")] < 0) do={ :set orphanlists ($orphanlists . $ol . ";") }
      }
    }
    :if ($orphan > 0) do={
      :log info ("vpn-ips-apply: removed " . $orphan . " stale entries of list(s) not in routing.yml: " . $orphanlists)
    }
  }

  # The staging list is applied - it goes away here. The union list 'vpn-dst' is
  # rebuilt by the next stage (vpn-dst-build): doing both in one script does not
  # fit into the 60 s a REST-started script is given on this router.
  :do { /ip firewall address-list remove $staged } on-error={ }
}

:log info "vpn-ips-apply: done"
