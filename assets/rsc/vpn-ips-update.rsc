# vpn-ips-update - stage the VPN destination address lists (ROS 7)
# Managed by mikrotik-routing - do not edit on the router.
#
# Stage 1 of the refresh: everything is collected into the staging list
# 'vpn-stage'; the second script 'vpn-ips-apply' swaps it into the live lists.
# A failed fetch therefore never empties a list - the staged data is simply
# incomplete and the apply step keeps the previous contents (see README).
#
# routing.yml is the only source of truth: an address is staged only if the
# configuration still names it, and vpn-ips-apply rebuilds every list that was
# staged completely, so an address that left routing.yml leaves the tunnel.
# A list that lost a source or a hostname to a network error is dropped from the
# staging instead: its live list then keeps the previous entries untouched (an
# incomplete staging must never shrink or empty a working list).
#
# Routed resources are NOT defined here. The arrays below are placeholders that
# are filled from routing.yml when the script is pushed:
#   LISTS - the service address lists of routing.yml
#   SRCS  - "<list>|<url>"   plain-text prefix list (https only)
#   HOSTS - "<list>|<name>"  resolved on the router (Cloudflare/Fastly anycast
#                            and other addresses that no ASN list covers). A
#                            name that starts with "*." is a wildcard zone: it
#                            is never resolved, its addresses are taken from
#                            the router's DNS cache, i.e. from the names the
#                            clients of this LAN actually asked for.
# Add or change a resource in routing.yml and run --setup (or --update to
# refresh the lists without rebuilding the configuration).
:local STAGE "vpn-stage"
:local LISTS {{APPLY_LISTS}}
:local SRCS {{SRCS}}
:local HOSTS {{HOSTS}}
:local FN "vpn-dl.txt"
:local FAIL 0
# Lists that lost a source or a hostname to a network error, written as
# ";<list>;<list>;" so that a membership test is a substring search.
:local FAILED ";"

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
  :if ($ok = 0) do={
    :set FAILED ($FAILED . $lname . ";")
    :log warning ("vpn-ips-update: cannot fetch " . $url)
  } else={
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
    } else={
      :set FAIL ($FAIL + 1)
      :set FAILED ($FAILED . $lname . ";")
      :log warning ("vpn-ips-update: " . $FN . " is missing after fetching " . $url)
    }
  }
}

# --- hostnames: resolve them on the router and stage every address -----------
# ':resolve' returns only the FIRST A record. The router's DNS cache (the very
# same cache that answers the LAN clients) holds the whole answer set, and a
# client may connect to any of those addresses - so all of them have to end up
# in the tunnel: after the resolving step the cache is scanned once and every A
# record that belongs to a configured name is staged (see the matching rules
# below). That is also what covers the CNAME targets Cloudflare and Akamai serve
# a zone from (<host>.cdn.cloudflare.net, <host>.edgekey.net,
# <host>.akamaiedge.net) - that is where the second anycast address lives.

:foreach s in=$HOSTS do={
  :local bar [:find $s "|"]
  :local target [:pick $s 0 $bar]
  :local h      [:pick $s ($bar + 1) [:len $s]]
  :local ip ""
  :local ok 0
  :local attempt 0
  :if ([:find $h "*"] = 0) do={
    # A wildcard entry ("*.example.com") is a pattern, not a name - the only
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
      :set FAILED ($FAILED . $target . ";")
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

# --- which cached names belong to the configuration --------------------------
# The cache is scanned ONCE: a full pass over /ip dns cache costs a couple of
# seconds on this router, so it must not be repeated per hostname. A cached A
# record is staged only when its name is
#   * the exact hostname from routing.yml, or
#   * the target of that hostname's CNAME record (up to two hops), or
#   * a name inside a wildcard zone ("*.<zone>" -> ends with ".<zone>").
# A name that merely CONTAINS a configured hostname is NOT staged: the old
# "contains" rule captured unrelated domains (a "t.co" entry also matched
# avatars.githubusercontent.com and quizlet.com - both end in "t.com"), so
# their addresses kept being tunnelled after the entry left routing.yml.
:local NAMES {"-"="-"}
# Wildcard zones, one entry per zone: ZTAILS holds ".zone" (the leading "*" is
# dropped), ZLISTS the address list of the same index. Two parallel arrays keep
# the per-record work down to one :find per zone - a per-record pass over the
# whole HOSTS array is what made stage 1 overrun the 60 s REST limit.
:local ZLISTS {"-"}
:local ZTAILS {"-"}
:foreach s in=$HOSTS do={
  :local nbar [:find $s "|"]
  :local nl [:pick $s 0 $nbar]
  :local nh [:pick $s ($nbar + 1) [:len $s]]
  :if ([:find $nh "*"] = 0) do={
    :local zi [:len $ZTAILS]
    :set ($ZTAILS->$zi) [:pick $nh 1 [:len $nh]]
    :set ($ZLISTS->$zi) $nl
  } else={
    :set ($NAMES->$nh) $nl
  }
}
# CNAME target -> list. First hop: the owner is a hostname from routing.yml.
# The DNS cache returns CNAME data with a trailing dot while A record names have
# none, so the dot is stripped here.
:local ALIAS {"-"="-"}
:foreach e in=[/ip dns cache find where type="CNAME"] do={
  :local dn [/ip dns cache get $e name]
  :if ([:typeof ($NAMES->$dn)] != "nothing") do={
    :local tgt [/ip dns cache get $e data]
    :if ([:pick $tgt ([:len $tgt] - 1) [:len $tgt]] = ".") do={ :set tgt [:pick $tgt 0 ([:len $tgt] - 1)] }
    :set ($ALIAS->$tgt) ($NAMES->$dn)
  }
}
# Second hop: the owner is a target found above (the Akamai chain
# <host>.edgekey.net -> e123.dscb.akamaiedge.net is two hops deep).
:foreach e in=[/ip dns cache find where type="CNAME"] do={
  :local dn2 [/ip dns cache get $e name]
  :if ([:typeof ($ALIAS->$dn2)] != "nothing") do={
    :local tgt2 [/ip dns cache get $e data]
    :if ([:pick $tgt2 ([:len $tgt2] - 1) [:len $tgt2]] = ".") do={ :set tgt2 [:pick $tgt2 0 ([:len $tgt2] - 1)] }
    :set ($ALIAS->$tgt2) ($ALIAS->$dn2)
  }
}

:local seen 0
:local fromcache 0
:foreach e in=[/ip dns cache find where type="A"] do={
  :local dn [/ip dns cache get $e name]
  :set seen ($seen + 1)
  :local hitlist ""
  :if ([:typeof ($NAMES->$dn)] != "nothing") do={ :set hitlist ($NAMES->$dn) }
  :if (($hitlist = "") and ([:typeof ($ALIAS->$dn)] != "nothing")) do={ :set hitlist ($ALIAS->$dn) }
  :if ($hitlist = "") do={
    # wildcard zones: a cheap substring test first, then the exact tail check
    # (there is no ends-with in RouterOS, hence the :pick comparison)
    :foreach zi,zt in=$ZTAILS do={
      :if (([:len $zt] > 0) and ([:find $dn $zt] >= 0)) do={
        :local zl [:len $zt]
        :if ([:pick $dn ([:len $dn] - $zl) [:len $dn]] = $zt) do={ :set hitlist [:pick $ZLISTS $zi] }
      }
    }
  }
  :if ($hitlist != "") do={
    :do {
      /ip firewall address-list add list=$STAGE address=([/ip dns cache get $e data] . "/32") comment=$hitlist
      :set fromcache ($fromcache + 1)
    } on-error={ }
  }
}
:log info ("vpn-ips-update: DNS cache scanned (" . $seen . " A records, " . $fromcache . " staged)")

# --- drop the lists whose staging is incomplete ------------------------------
# A failed fetch or a failed resolve makes the staging incomplete, and applying it
# would shrink the live list (that is how a nightly run once cut vpn-youtube from
# 107 to 47 entries). Such a list is removed from the staging here, so
# vpn-ips-apply leaves the live list untouched and the next successful run
# refreshes it again.
:local failed 0
:foreach l in=$LISTS do={
  :if ([:find $FAILED (";" . $l . ";")] >= 0) do={
    :local drop [/ip firewall address-list find where list=$STAGE and comment=$l]
    :if ([:len $drop] > 0) do={ /ip firewall address-list remove $drop }
    :set failed ($failed + 1)
    :log warning ("vpn-ips-update: " . $l . " is incomplete - its live list keeps the previous entries")
  }
}
:log info ("vpn-ips-update: " . ([:len $LISTS] - $failed) . " of " . [:len $LISTS] . " list(s) staged completely")

# --- summary -----------------------------------------------------------------
# The staged data is NOT applied here: swapping it into the live lists is done by
# the second script 'vpn-ips-apply'. A script started over the REST API is killed
# by the router after 60 s ('Session closed'), and the whole refresh does not fit
# into that budget on this box - hence the two stages.
:local total [:len [/ip firewall address-list find where list=$STAGE]]
:log info ("vpn-ips-update: staged " . $total . " entries, failed sources/hosts: " . $FAIL)
:log info "vpn-ips-update: done"
