# vpn-ips-update - stage the VPN destination address lists (ROS 7)
# Managed by mikrotik-routing - do not edit on the router.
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
