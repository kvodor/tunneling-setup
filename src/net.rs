//! Minimal IP prefix handling: parsing and containment for IPv4/IPv6.
//!
//! `std` has `IpAddr` but no prefix type; the acceptance checks need to know
//! whether the address curl connected to is covered by `vpn-dst`, so a small
//! prefix type of our own is enough.

use std::fmt;
use std::net::IpAddr;
use std::str::FromStr;

/// An IP prefix (`1.2.3.0/24`, `10.0.0.1/32`, `2001:db8::/32`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Prefix {
    addr: IpAddr,
    len: u8,
}

impl Prefix {
    /// Parses `addr/len`; a bare address is rejected (the caller decides the
    /// mask - RouterOS stores a `/32` entry without the mask).
    pub fn parse(s: &str) -> Option<Prefix> {
        let (addr, len) = s.split_once('/')?;
        let addr = IpAddr::from_str(addr.trim()).ok()?;
        let len: u8 = len.trim().parse().ok()?;
        let max = match addr {
            IpAddr::V4(_) => 32,
            IpAddr::V6(_) => 128,
        };
        if len > max {
            return None;
        }
        Some(Prefix { addr, len })
    }

    /// A single host (`a.b.c.d/32`).
    pub fn host(addr: IpAddr) -> Prefix {
        let len = match addr {
            IpAddr::V4(_) => 32,
            IpAddr::V6(_) => 128,
        };
        Prefix { addr, len }
    }

    /// Whether `ip` belongs to the prefix.
    pub fn contains(&self, ip: IpAddr) -> bool {
        match (self.addr, ip) {
            (IpAddr::V4(net), IpAddr::V4(ip)) => {
                let mask = v4_mask(self.len);
                (u32::from(net) & mask) == (u32::from(ip) & mask)
            }
            (IpAddr::V6(net), IpAddr::V6(ip)) => {
                let mask = v6_mask(self.len);
                (u128::from(net) & mask) == (u128::from(ip) & mask)
            }
            _ => false,
        }
    }
}

impl fmt::Display for Prefix {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}/{}", self.addr, self.len)
    }
}

fn v4_mask(len: u8) -> u32 {
    if len == 0 {
        0
    } else {
        u32::MAX << (32 - u32::from(len))
    }
}

fn v6_mask(len: u8) -> u128 {
    if len == 0 {
        0
    } else {
        u128::MAX << (128 - u32::from(len))
    }
}

/// True when `s` is an IP address (`192.168.88.186`, `::1`).
pub fn is_ip(s: &str) -> bool {
    IpAddr::from_str(s).is_ok()
}

/// True when `s` is an `addr/len` prefix.
pub fn is_prefix(s: &str) -> bool {
    Prefix::parse(s).is_some()
}

/// A single host as a prefix: RouterOS stores `1.2.3.4` for a `/32` entry.
pub fn parse_prefix_or_host(s: &str) -> Option<Prefix> {
    if let Some(p) = Prefix::parse(s) {
        return Some(p);
    }
    IpAddr::from_str(s).ok().map(Prefix::host)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_prefixes_and_hosts() {
        assert_eq!(
            Prefix::parse("10.0.0.0/8").unwrap().to_string(),
            "10.0.0.0/8"
        );
        assert!(Prefix::parse("10.0.0.0/33").is_none());
        assert!(Prefix::parse("10.0.0.0").is_none());
        let host = parse_prefix_or_host("1.2.3.4").unwrap();
        assert_eq!(host.to_string(), "1.2.3.4/32");
        assert!(parse_prefix_or_host("not-an-ip").is_none());
    }

    #[test]
    fn contains_respects_the_mask() {
        let p = Prefix::parse("74.125.0.0/16").unwrap();
        assert!(p.contains("74.125.131.198".parse().unwrap()));
        assert!(!p.contains("74.126.1.1".parse().unwrap()));
        let v6 = Prefix::parse("2001:db8::/32").unwrap();
        assert!(v6.contains("2001:db8::1".parse().unwrap()));
        assert!(!v6.contains("74.125.1.1".parse().unwrap()));
        assert!(Prefix::parse("0.0.0.0/0")
            .unwrap()
            .contains("8.8.8.8".parse().unwrap()));
    }
}
