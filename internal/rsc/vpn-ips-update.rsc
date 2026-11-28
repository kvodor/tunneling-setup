# vpn-ips-update - stage the VPN destination address lists (ROS 7)
# Managed by mikrotik-routing - do not edit on the router.
#
# Stage 1 of the refresh: everything is collected into the staging list
# 'vpn-stage'; the second script 'vpn-ips-apply' swaps it into the live lists.
# A failed fetch therefore never empties a list - the staged data is simply
# incomplete and the apply step keeps the previous contents (see README).
#
# Routed resources are NOT defined here. The arrays below are placeholders that
# are filled from routing.yml when the script is pushed:
#   SRCS  - "<list>|<url>"   plain-text prefix list (https only)
#   HOSTS - "<list>|<name>"  resolved on the router (Cloudflare/Fastly anycast
#                            and other addresses that no ASN list covers). A
#                            name that starts with "*." is a wildcard zone: it
#                            is never resolved, its addresses are taken from
#                            the router's DNS cache, i.e. from the names the
#                            clients of this LAN actually asked for.
# Add or change a resource in routing.yml and run --setup (or --update to
# refresh the lists without rebuilding the configuration).
#
:local STAGE "vpn-stage"
:local SRCS {{SRCS}}
# Hostnames resolved on the router, written as "address-list|hostname" (the
# same '|' convention the sources above use): clients resolve them through this
# router's DNS server, and no ASN list covers them. A hostname starting with
# "*." is a wildcard entry - see the note about Modirum above.
:local HOSTS {{HOSTS}}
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
