//! The routing configuration (`routing.yml`): which services go through the
//! tunnel, where their IP lists come from, which hostnames to resolve on the
//! router, which wildcard zones to watch and which acceptance checks to run.
//!
//! The file holds data only - no routing logic. The RouterOS scripts stay in
//! `assets/rsc`; this module supplies the arrays they need (lists, sources,
//! hosts, wildcards) and the checks for `--test`.

use std::collections::HashSet;
use std::env;
use std::fs;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};

use crate::net;

/// The only configuration schema this build understands.
pub const VERSION: u32 = 1;

/// Looked up next to the binary when neither `--config` nor `CONFIG_FILE` is
/// given.
pub const DEFAULT_FILE_NAME: &str = "routing.yml";

/// List names from the earlier attempts. They are not part of the configuration
/// any more, but `--cleanup` removes them so that an old stand gets cleaned up
/// completely.
pub const LEGACY_LISTS: [&str; 6] = [
    "toVPN",
    "toVPN-Telegram",
    "vpn-test-list",
    "p2-stage",
    "p3-list",
    "p3rest",
];

/// The whole `routing.yml`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(deny_unknown_fields, default)]
pub struct Routing {
    pub version: u32,
    pub router: Router,
    pub schedule: Schedule,
    pub services: Vec<Service>,
    pub tests: Vec<Test>,

    /// File the configuration was read from (not part of the YAML).
    #[serde(skip)]
    pub path: String,
}

/// The stand parameters that used to live in `.env`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(deny_unknown_fields, default)]
pub struct Router {
    pub host: String,
    pub table: String,
    pub dst_list: String,
    pub stage_list: String,
    pub lan_subnet: String,
    pub tunnel_gw: String,
}

/// The two RouterOS scheduler intervals.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(deny_unknown_fields, default)]
pub struct Schedule {
    pub refresh: String,
    pub wildcard_sync: String,
}

/// One address list on the router and the way it is filled.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(deny_unknown_fields, default)]
pub struct Service {
    pub name: String,
    pub list: String,
    pub sources: Vec<String>,
    pub hosts: Vec<String>,
    pub wildcards: Vec<String>,
}

/// One acceptance check (`--test`).
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(deny_unknown_fields, default)]
pub struct Test {
    pub name: String,
    pub url: String,
    pub marker: String,
    pub min_size: i64,
    pub codes: Vec<String>,
}

/// The file to read: an explicitly given path (`--config`), otherwise
/// `CONFIG_FILE`, otherwise `routing.yml` next to the binary.
pub fn resolve_path(explicit: &str) -> Result<String, String> {
    resolve_path_with(
        explicit,
        env::var("CONFIG_FILE").ok(),
        env::current_exe().ok(),
    )
}

fn resolve_path_with(
    explicit: &str,
    env_file: Option<String>,
    exe: Option<PathBuf>,
) -> Result<String, String> {
    if !explicit.trim().is_empty() {
        return Ok(explicit.trim().to_string());
    }
    if let Some(p) = env_file {
        let p = p.trim();
        if !p.is_empty() {
            return Ok(p.to_string());
        }
    }
    let exe = exe.ok_or_else(|| "cannot determine the executable path".to_string())?;
    let dir = exe.parent().unwrap_or_else(|| Path::new("."));
    Ok(dir.join(DEFAULT_FILE_NAME).to_string_lossy().into_owned())
}

/// Reads and validates the YAML file. Unknown fields are an error: a typo in the
/// configuration must not be ignored silently.
pub fn load(path: &str) -> Result<Routing, String> {
    let data = match fs::read(path) {
        Ok(d) => d,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            return Err(format!(
                "{path} not found - copy routing.example.yml to {path}"
            ));
        }
        Err(e) => return Err(e.to_string()),
    };
    let text = String::from_utf8_lossy(&data).replace('\r', "");
    if text.trim().is_empty() {
        return Err(format!("{path}: file is empty"));
    }
    let mut cfg: Routing = serde_yaml::from_str(&text).map_err(|e| format!("{path}: {e}"))?;
    cfg.path = path.to_string();
    cfg.validate().map_err(|e| format!("{path}: {e}"))?;
    Ok(cfg)
}

fn q(s: &str) -> String {
    format!("{s:?}")
}

fn is_name(s: &str) -> bool {
    !s.is_empty()
        && s.chars()
            .all(|c| c.is_ascii_alphanumeric() || c == '_' || c == '-')
}

/// `^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`
fn is_host_name(s: &str) -> bool {
    let b = s.as_bytes();
    if b.is_empty() {
        return false;
    }
    let edge = |c: u8| c.is_ascii_alphanumeric();
    if !edge(b[0]) || !edge(b[b.len() - 1]) {
        return false;
    }
    b.iter()
        .all(|&c| c.is_ascii_alphanumeric() || c == b'.' || c == b'-')
}

/// `^\*\.[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])$`
fn is_zone(s: &str) -> bool {
    match s.strip_prefix("*.") {
        Some(rest) => is_host_name(rest),
        None => false,
    }
}

/// `^([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]$`
fn is_time(s: &str) -> bool {
    let b = s.as_bytes();
    if b.len() != 8 || b[2] != b':' || b[5] != b':' {
        return false;
    }
    let two = |hi: u8, lo: u8| -> Option<u32> {
        let h = (hi as char).to_digit(10)?;
        let l = (lo as char).to_digit(10)?;
        Some(h * 10 + l)
    };
    let (Some(h), Some(m), Some(sec)) = (two(b[0], b[1]), two(b[3], b[4]), two(b[6], b[7])) else {
        return false;
    };
    h <= 23 && m <= 59 && sec <= 59
}

/// `^[1-9][0-9]*[smhd]$`
fn is_interval(s: &str) -> bool {
    let b = s.as_bytes();
    if b.len() < 2 {
        return false;
    }
    let (digits, unit) = b.split_at(b.len() - 1);
    matches!(unit[0], b's' | b'm' | b'h' | b'd')
        && digits[0].is_ascii_digit()
        && digits[0] != b'0'
        && digits.iter().all(|c| c.is_ascii_digit())
}

/// `^[1-5][0-9][0-9]$`
fn is_code(s: &str) -> bool {
    let b = s.as_bytes();
    b.len() == 3 && (b'1'..=b'5').contains(&b[0]) && b[1].is_ascii_digit() && b[2].is_ascii_digit()
}

impl Routing {
    /// Checks the whole file. The error names the field
    /// (`services[2].hosts[0]: ...`), so a typo is easy to find.
    pub fn validate(&self) -> Result<(), String> {
        if self.version != VERSION {
            return Err(format!(
                "version: {}, want {} (this build understands only version {})",
                self.version, VERSION, VERSION
            ));
        }
        self.router.validate()?;
        self.schedule.validate()?;
        if self.services.is_empty() {
            return Err("services: at least one service is required".into());
        }
        if self.tests.is_empty() {
            return Err("tests: at least one acceptance check is required".into());
        }

        let mut used: Vec<(&str, &str)> = Vec::new();
        for (i, s) in self.services.iter().enumerate() {
            s.validate(self)
                .map_err(|e| format!("services[{i}] ({}): {e}", s.name))?;
            if let Some((_, prev)) = used.iter().find(|(list, _)| *list == s.list.as_str()) {
                return Err(format!(
                    "services[{i}].list: {} is already used by service {}",
                    q(&s.list),
                    q(prev)
                ));
            }
            used.push((s.list.as_str(), s.name.as_str()));
        }

        let mut names = HashSet::new();
        for (i, t) in self.tests.iter().enumerate() {
            t.validate()
                .map_err(|e| format!("tests[{i}] ({}): {e}", t.name))?;
            if !names.insert(t.name.as_str()) {
                return Err(format!("tests[{i}].name: {} is used twice", q(&t.name)));
            }
        }
        Ok(())
    }
}

impl Router {
    fn validate(&self) -> Result<(), String> {
        if self.host.is_empty() {
            return Err("router.host: empty".into());
        }
        if self.host.contains("://") || self.host.contains(['/', ' ', '\t']) {
            return Err(format!(
                "router.host: {} must be a host or host:port without a scheme",
                q(&self.host)
            ));
        }
        for (name, value) in [
            ("table", &self.table),
            ("dst_list", &self.dst_list),
            ("stage_list", &self.stage_list),
        ] {
            if !is_name(value) {
                return Err(format!(
                    "router.{name}: {} must match ^[A-Za-z0-9_-]+$",
                    q(value)
                ));
            }
        }
        if self.table == self.dst_list
            || self.table == self.stage_list
            || self.dst_list == self.stage_list
        {
            return Err("router: table, dst_list and stage_list must be different".into());
        }
        if !net::is_prefix(&self.lan_subnet) {
            return Err(format!(
                "router.lan_subnet: {} is not a CIDR prefix",
                q(&self.lan_subnet)
            ));
        }
        if !net::is_ip(&self.tunnel_gw) {
            return Err(format!(
                "router.tunnel_gw: {} is not an IP address",
                q(&self.tunnel_gw)
            ));
        }
        Ok(())
    }
}

impl Schedule {
    fn validate(&self) -> Result<(), String> {
        if !is_time(&self.refresh) {
            return Err(format!(
                "schedule.refresh: {} is not a HH:MM:SS time",
                q(&self.refresh)
            ));
        }
        if !is_interval(&self.wildcard_sync) {
            return Err(format!(
                "schedule.wildcard_sync: {} is not an interval like 5m",
                q(&self.wildcard_sync)
            ));
        }
        Ok(())
    }
}

impl Service {
    fn validate(&self, cfg: &Routing) -> Result<(), String> {
        if self.name.is_empty() {
            return Err("name: empty".into());
        }
        if !is_name(&self.list) {
            return Err(format!(
                "list: {} must match ^[A-Za-z0-9_-]+$",
                q(&self.list)
            ));
        }
        if self.list == cfg.router.dst_list || self.list == cfg.router.stage_list {
            return Err(format!(
                "list: {} is reserved for the union/staging list",
                q(&self.list)
            ));
        }
        if LEGACY_LISTS.contains(&self.list.as_str()) {
            return Err(format!(
                "list: {} is a legacy name - pick another one",
                q(&self.list)
            ));
        }
        if self.sources.is_empty() && self.hosts.is_empty() && self.wildcards.is_empty() {
            return Err(
                "sources/hosts/wildcards: the service has nothing to put into its list".into(),
            );
        }
        for (i, src) in self.sources.iter().enumerate() {
            validate_source(src).map_err(|e| format!("sources[{i}]: {e}"))?;
        }
        for (i, host) in self.hosts.iter().enumerate() {
            if host.starts_with('*') {
                return Err(format!(
                    "hosts[{i}]: {} is a wildcard - move it to wildcards",
                    q(host)
                ));
            }
            if !is_host_name(host) || !host.contains('.') {
                return Err(format!("hosts[{i}]: {} is not a valid hostname", q(host)));
            }
        }
        for (i, zone) in self.wildcards.iter().enumerate() {
            if !is_zone(zone) {
                return Err(format!(
                    "wildcards[{i}]: {} must look like *.example.com",
                    q(zone)
                ));
            }
        }
        Ok(())
    }
}

fn validate_source(raw: &str) -> Result<(), String> {
    if raw.contains([' ', '"', '\'', '\\']) {
        return Err(format!(
            "{}: quotes, spaces and backslashes are not allowed",
            q(raw)
        ));
    }
    let Some(rest) = raw.strip_prefix("https://") else {
        return Err(format!("{}: only https:// sources are allowed", q(raw)));
    };
    let host = rest.split(['/', '?', '#']).next().unwrap_or("");
    let host = host.rsplit('@').next().unwrap_or("");
    if host.is_empty() {
        return Err(format!("{}: no host", q(raw)));
    }
    Ok(())
}

impl Test {
    fn validate(&self) -> Result<(), String> {
        if self.name.is_empty() {
            return Err("name: empty".into());
        }
        let ok_url = self
            .url
            .strip_prefix("https://")
            .map(|rest| !rest.split(['/', '?', '#']).next().unwrap_or("").is_empty())
            .unwrap_or(false);
        if !ok_url {
            return Err(format!("url: {} must be an https URL", q(&self.url)));
        }
        if self.min_size <= 0 {
            return Err(format!("min_size: {} must be positive", self.min_size));
        }
        for (i, code) in self.codes.iter().enumerate() {
            if !is_code(code) {
                return Err(format!(
                    "codes[{i}]: {} is not an HTTP status code",
                    q(code)
                ));
            }
        }
        Ok(())
    }

    /// The HTTP codes the check accepts; 200 by default.
    pub fn accepted_codes(&self) -> Vec<String> {
        if self.codes.is_empty() {
            vec!["200".to_string()]
        } else {
            self.codes.clone()
        }
    }
}

impl Routing {
    /// The per-service address lists in configuration order.
    pub fn service_lists(&self) -> Vec<String> {
        self.services.iter().map(|s| s.list.clone()).collect()
    }

    /// `"<list>|<url>"` entries in configuration order.
    pub fn sources(&self) -> Vec<String> {
        let mut out = Vec::new();
        for s in &self.services {
            for src in &s.sources {
                out.push(format!("{}|{}", s.list, src));
            }
        }
        out
    }

    /// `"<list>|<host>"` for every hostname and wildcard. Wildcards keep their
    /// leading `*.` - the RouterOS script skips them in the resolve loop and
    /// fills them from the DNS cache.
    pub fn hosts(&self) -> Vec<String> {
        let mut out = Vec::new();
        for s in &self.services {
            for host in &s.hosts {
                out.push(format!("{}|{}", s.list, host));
            }
            for zone in &s.wildcards {
                out.push(format!("{}|{}", s.list, zone));
            }
        }
        out
    }

    /// `"<list>|*.<zone>"` pairs for `vpn-host-sync`.
    pub fn wildcards(&self) -> Vec<String> {
        let mut out = Vec::new();
        for s in &self.services {
            for zone in &s.wildcards {
                out.push(format!("{}|{}", s.list, zone));
            }
        }
        out
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sample() -> Routing {
        Routing {
            version: 1,
            router: Router {
                host: "192.168.88.1".into(),
                table: "vpn".into(),
                dst_list: "vpn-dst".into(),
                stage_list: "vpn-stage".into(),
                lan_subnet: "192.168.88.0/24".into(),
                tunnel_gw: "192.168.88.186".into(),
            },
            schedule: Schedule {
                refresh: "04:30:00".into(),
                wildcard_sync: "5m".into(),
            },
            services: vec![Service {
                name: "first".into(),
                list: "vpn-first".into(),
                sources: vec!["https://example.com/a.txt".into()],
                hosts: vec!["first.example.com".into()],
                wildcards: vec!["*.first.example.com".into()],
            }],
            tests: vec![Test {
                name: "first".into(),
                url: "https://example.com/robots.txt".into(),
                marker: "User-agent".into(),
                min_size: 10,
                codes: vec![],
            }],
            path: String::new(),
        }
    }

    #[test]
    fn derived_arrays_follow_the_configuration_order() {
        let cfg = sample();
        assert_eq!(cfg.service_lists(), vec!["vpn-first"]);
        assert_eq!(cfg.sources(), vec!["vpn-first|https://example.com/a.txt"]);
        assert_eq!(
            cfg.hosts(),
            vec![
                "vpn-first|first.example.com",
                "vpn-first|*.first.example.com"
            ]
        );
        assert_eq!(cfg.wildcards(), vec!["vpn-first|*.first.example.com"]);
        assert_eq!(cfg.tests[0].accepted_codes(), vec!["200"]);
        assert!(LEGACY_LISTS.contains(&"toVPN"));
    }

    #[test]
    fn the_repository_configuration_is_valid() {
        let path = concat!(env!("CARGO_MANIFEST_DIR"), "/routing.yml");
        let cfg = load(path).unwrap();
        assert_eq!(cfg.version, VERSION);
        assert!(cfg.service_lists().contains(&"vpn-extra".to_string()));
        assert!(cfg
            .hosts()
            .iter()
            .any(|h| h == "vpn-extra|acs.3ds.modirum.com"));
        assert!(cfg
            .wildcards()
            .iter()
            .any(|w| w == "vpn-extra|*.guitar-pro.eu"));
    }

    #[test]
    fn validation_rejects_common_mistakes() {
        let mut cfg = sample();
        cfg.version = 2;
        assert!(cfg.validate().unwrap_err().contains("version:"));

        let mut cfg = sample();
        cfg.services[0].list = "vpn-dst".into();
        assert!(cfg.validate().unwrap_err().contains("reserved"));

        let mut cfg = sample();
        cfg.services[0].hosts = vec!["*.example.com".into()];
        assert!(cfg.validate().unwrap_err().contains("move it to wildcards"));

        let mut cfg = sample();
        cfg.services[0].sources = vec!["http://example.com/a.txt".into()];
        assert!(cfg.validate().unwrap_err().contains("only https://"));

        let mut cfg = sample();
        cfg.services[0].hosts = vec!["localhost".into()];
        assert!(cfg.validate().unwrap_err().contains("not a valid hostname"));

        let mut cfg = sample();
        cfg.services.push(cfg.services[0].clone());
        assert!(cfg.validate().unwrap_err().contains("already used"));

        let mut cfg = sample();
        cfg.tests.push(cfg.tests[0].clone());
        assert!(cfg.validate().unwrap_err().contains("used twice"));

        let mut cfg = sample();
        cfg.router.tunnel_gw = "not-an-ip".into();
        assert!(cfg.validate().unwrap_err().contains("not an IP address"));
    }

    #[test]
    fn predicate_helpers_match_the_parser() {
        assert!(is_name("vpn-extra_1"));
        assert!(!is_name("vpn extra"));
        assert!(is_time("04:30:00"));
        assert!(!is_time("24:00:00"));
        assert!(is_interval("5m"));
        assert!(!is_interval("05m"));
        assert!(is_zone("*.x.com"));
        assert!(!is_zone("x.com"));
        assert!(is_code("403"));
        assert!(!is_code("600"));
    }
}
