//! Stand parameters from `.env`.
//!
//! The file is read with CR stripped from every line (Windows editors write CRLF
//! and a stray `\r` inside MT_PASS breaks the REST login), `KEY=VALUE` pairs are
//! taken verbatim, unknown keys are ignored, and every parameter except
//! MT_USER/MT_PASS has a built-in default that also applies when the value is
//! empty. Values can also come from the environment; the file overrides them.

use std::collections::HashMap;
use std::env;
use std::fs;
use std::io::ErrorKind;
use std::path::{Path, PathBuf};

/// Looked up next to the binary when `ENV_FILE` is not set.
pub const DEFAULT_FILE_NAME: &str = ".env";

// Built-in stand defaults.
pub const DEFAULT_HOST: &str = "192.168.88.1";
pub const DEFAULT_LAN_SUBNET: &str = "192.168.88.0/24";
pub const DEFAULT_TUNNEL_GW: &str = "192.168.88.186";
pub const DEFAULT_TABLE: &str = "vpn";
pub const DEFAULT_DST_LIST: &str = "vpn-dst";
pub const DEFAULT_STAGE_LIST: &str = "vpn-stage";
pub const DEFAULT_SCHED_TIME: &str = "04:30:00";
pub const DEFAULT_SYNC_INTERVAL: &str = "5m";

/// Parameters the tool understands; the same names are read from the environment
/// (bash sources `.env` on top of the shell environment).
pub const KNOWN_KEYS: [&str; 10] = [
    "MT_HOST",
    "MT_USER",
    "MT_PASS",
    "LAN_SUBNET",
    "TUNNEL_GW",
    "TABLE",
    "DST_LIST",
    "STAGE_LIST",
    "SCHED_TIME",
    "SYNC_INTERVAL",
];

/// Marks every object the tool creates (rules, scripts, schedulers). Not
/// configurable - `.env` carries parameters only.
pub const TAG: &str = "vpn-tunnel:";

// RouterOS script names. Like TAG they are fixed.
pub const SETUP_SCRIPT: &str = "vpn-setup";
pub const UPDATE_SCRIPT: &str = "vpn-ips-update";
pub const APPLY_SCRIPT: &str = "vpn-ips-apply";
pub const DST_SCRIPT: &str = "vpn-dst-build";
pub const SYNC_SCRIPT: &str = "vpn-host-sync";
pub const CLEANUP_SCRIPT: &str = "vpn-cleanup";

/// The stand configuration read from `.env`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Config {
    /// Env file that was read (or attempted).
    pub path: String,
    /// File existed and was read.
    pub found: bool,

    /// MT_HOST - RouterOS REST API host.
    pub host: String,
    /// MT_USER - required, no default.
    pub user: String,
    /// MT_PASS - required, no default.
    pub pass: String,

    /// LAN_SUBNET - clients whose traffic goes to the tunnel.
    pub lan_subnet: String,
    /// TUNNEL_GW - RaspberryPi, the tunnel gateway.
    pub tunnel_gw: String,
    /// TABLE - routing table for tunnel traffic.
    pub table: String,
    /// DST_LIST - union address list read by mangle/raw.
    pub dst_list: String,
    /// STAGE_LIST - staging address list of the updater.
    pub stage_list: String,
    /// SCHED_TIME - daily IP list refresh time.
    pub sched_time: String,
    /// SYNC_INTERVAL - wildcard top-up interval.
    pub sync_interval: String,
}

impl Config {
    /// The configuration in effect when `.env` is absent.
    pub fn default_with_path(path: &str) -> Self {
        Config {
            path: path.to_string(),
            found: false,
            host: DEFAULT_HOST.to_string(),
            user: String::new(),
            pass: String::new(),
            lan_subnet: DEFAULT_LAN_SUBNET.to_string(),
            tunnel_gw: DEFAULT_TUNNEL_GW.to_string(),
            table: DEFAULT_TABLE.to_string(),
            dst_list: DEFAULT_DST_LIST.to_string(),
            stage_list: DEFAULT_STAGE_LIST.to_string(),
            sched_time: DEFAULT_SCHED_TIME.to_string(),
            sync_interval: DEFAULT_SYNC_INTERVAL.to_string(),
        }
    }

    /// RouterOS REST API base URL (bash: `REST="http://$MIKROTIK/rest"`).
    pub fn rest(&self) -> String {
        format!("http://{}/rest", self.host)
    }

    /// Both MT_USER and MT_PASS must be non-empty, otherwise the caller exits
    /// with code 2.
    pub fn require_credentials(&self) -> Result<(), String> {
        if !self.user.is_empty() && !self.pass.is_empty() {
            return Ok(());
        }
        Err(format!(
            "RouterOS credentials are not set: fill MT_USER/MT_PASS in {} (template: .env.example)",
            self.path
        ))
    }
}

/// The env file to read: `ENV_FILE` if set, otherwise `.env` next to the
/// executable (bash looks for it next to the script).
pub fn resolve_path() -> Result<String, String> {
    resolve_path_with(env::var("ENV_FILE").ok(), env::current_exe().ok())
}

fn resolve_path_with(env_file: Option<String>, exe: Option<PathBuf>) -> Result<String, String> {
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

/// Reads the parameters: the environment first (like the shell that sources
/// `.env`), then the file on top of it. A missing file is not an error: the
/// defaults (and any environment values) apply and `found` stays false. Only
/// unreadable/corrupt files fail.
pub fn load(path: &str) -> Result<Config, String> {
    let env: HashMap<String, String> = KNOWN_KEYS
        .iter()
        .filter_map(|k| env::var(k).ok().map(|v| (k.to_string(), v)))
        .collect();
    load_with(path, &env)
}

fn load_with(path: &str, env: &HashMap<String, String>) -> Result<Config, String> {
    let mut cfg = Config::default_with_path(path);
    let mut values = env.clone();

    match fs::read(path) {
        Ok(raw) => {
            cfg.found = true;
            let text = String::from_utf8_lossy(&raw).replace('\r', "");
            values.extend(parse(&text));
        }
        Err(e) if e.kind() == ErrorKind::NotFound => {}
        Err(e) => return Err(e.to_string()),
    }

    let set = |key: &str, dst: &mut String| {
        if let Some(v) = values.get(key) {
            if !v.is_empty() {
                *dst = v.clone();
            }
        }
    };
    set("MT_HOST", &mut cfg.host);
    set("LAN_SUBNET", &mut cfg.lan_subnet);
    set("TUNNEL_GW", &mut cfg.tunnel_gw);
    set("TABLE", &mut cfg.table);
    set("DST_LIST", &mut cfg.dst_list);
    set("STAGE_LIST", &mut cfg.stage_list);
    set("SCHED_TIME", &mut cfg.sched_time);
    set("SYNC_INTERVAL", &mut cfg.sync_interval);
    // no defaults for the credentials - they live in .env (or the environment)
    if let Some(v) = values.get("MT_USER") {
        cfg.user = v.clone();
    }
    if let Some(v) = values.get("MT_PASS") {
        cfg.pass = v.clone();
    }
    Ok(cfg)
}

/// Splits `KEY=VALUE` lines. Blank lines and whole-line comments are skipped, an
/// optional `export ` prefix is accepted, surrounding quotes are stripped.
fn parse(raw: &str) -> HashMap<String, String> {
    let mut values = HashMap::new();
    for line in raw.split('\n') {
        let mut s = line.trim();
        if s.is_empty() || s.starts_with('#') {
            continue;
        }
        if let Some(rest) = s.strip_prefix("export ") {
            s = rest.trim();
        }
        let Some(eq) = s.find('=') else { continue };
        if eq == 0 {
            continue;
        }
        let key = s[..eq].trim().to_string();
        let mut val = s[eq + 1..].trim().to_string();
        let n = val.len();
        if n >= 2 {
            let bytes = val.as_bytes();
            if (bytes[0] == b'"' && bytes[n - 1] == b'"')
                || (bytes[0] == b'\'' && bytes[n - 1] == b'\'')
            {
                val = val[1..n - 1].to_string();
            }
        }
        values.insert(key, val);
    }
    values
}

#[cfg(test)]
mod tests {
    use super::*;

    fn env(pairs: &[(&str, &str)]) -> HashMap<String, String> {
        pairs
            .iter()
            .map(|(k, v)| (k.to_string(), v.to_string()))
            .collect()
    }

    fn temp_file(name: &str, content: &str) -> String {
        let dir = std::env::temp_dir().join(format!(
            "mikrotik-routing-test-{}-{}",
            std::process::id(),
            name
        ));
        fs::create_dir_all(&dir).unwrap();
        let path = dir.join(".env");
        fs::write(&path, content).unwrap();
        path.to_string_lossy().into_owned()
    }

    #[test]
    fn defaults_apply_without_a_file() {
        let path = std::env::temp_dir()
            .join("absent-mikrotik-env")
            .to_string_lossy()
            .into_owned();
        let cfg = load_with(&path, &env(&[])).unwrap();
        assert!(!cfg.found);
        assert_eq!(cfg.host, DEFAULT_HOST);
        assert_eq!(cfg.dst_list, DEFAULT_DST_LIST);
        assert_eq!(cfg.sched_time, DEFAULT_SCHED_TIME);
        assert_eq!(cfg.rest(), "http://192.168.88.1/rest");
    }

    #[test]
    fn parse_handles_quotes_comments_and_export() {
        let values = parse(
            "# comment\n\nMT_HOST=10.0.0.1\r\nexport MT_USER = \"admin\"\nMT_PASS='pass'\nno-equals\n=bad\n",
        );
        assert_eq!(values["MT_HOST"], "10.0.0.1");
        assert_eq!(values["MT_USER"], "admin");
        assert_eq!(values["MT_PASS"], "pass");
        assert!(!values.contains_key("no-equals"));
        assert!(!values.contains_key(""));
    }

    #[test]
    fn file_overrides_the_environment_and_cr_is_stripped() {
        let path = temp_file("override", "MT_HOST=10.1.1.1\r\nMT_PASS=secret\r\n");
        let cfg = load_with(&path, &env(&[("MT_HOST", "9.9.9.9"), ("MT_USER", "admin")])).unwrap();
        assert!(cfg.found);
        assert_eq!(cfg.host, "10.1.1.1");
        assert_eq!(cfg.user, "admin"); // from the environment
        assert_eq!(cfg.pass, "secret"); // from the file
    }

    #[test]
    fn empty_values_do_not_override_defaults() {
        let path = temp_file("empty", "TABLE=\nDST_LIST=\n");
        let cfg = load_with(&path, &env(&[])).unwrap();
        assert_eq!(cfg.table, DEFAULT_TABLE);
        assert_eq!(cfg.dst_list, DEFAULT_DST_LIST);
    }

    #[test]
    fn credentials_are_required_for_router_modes() {
        let path = std::env::temp_dir()
            .join("missing")
            .to_string_lossy()
            .into_owned();
        let mut cfg = Config::default_with_path(&path);
        let err = cfg.require_credentials().unwrap_err();
        assert!(err.contains("RouterOS credentials are not set"));
        assert!(err.contains(&path));
        cfg.user = "admin".into();
        cfg.pass = "admin".into();
        assert!(cfg.require_credentials().is_ok());
    }

    #[test]
    fn resolve_path_prefers_env_file() {
        let path = resolve_path_with(Some(" /tmp/x.env ".into()), None).unwrap();
        assert_eq!(path, "/tmp/x.env");
        let path =
            resolve_path_with(None, Some(PathBuf::from("/opt/bin/mikrotik-routing"))).unwrap();
        assert!(path.ends_with(".env"));
        assert!(path.contains("opt"));
    }
}
