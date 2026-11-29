//! Human-readable output: the coloured helpers, the environment block and the
//! state report. The escape sequences and the spacing are stable, so the output
//! can be diffed between runs and machines.

use std::io::{self, Write};

use serde_json::Value;

use crate::config::{self, Config};
use crate::ros::Client;

// ANSI sequences, same as the bash helpers.
pub const GREEN: &str = "\x1b[32m";
pub const YELLOW: &str = "\x1b[33m";
pub const RED: &str = "\x1b[31m";
pub const BOLD: &str = "\x1b[1m";
pub const RESET: &str = "\x1b[0m";

/// Writes the report. Everything goes to the inner writer (stdout normally,
/// stderr in a `--dry-run`, where the plan keeps stdout clean).
pub struct Printer<'a> {
    pub out: &'a mut dyn Write,
}

impl<'a> Printer<'a> {
    pub fn new(out: &'a mut dyn Write) -> Self {
        Printer { out }
    }

    /// A plain line (no colour), like `printf` in bash.
    pub fn line(&mut self, text: &str) -> io::Result<()> {
        writeln!(self.out, "{text}")
    }

    /// A line without the trailing newline.
    pub fn raw(&mut self, text: &str) -> io::Result<()> {
        write!(self.out, "{text}")
    }

    /// A green line.
    pub fn ok(&mut self, text: &str) -> io::Result<()> {
        self.colored(GREEN, text)
    }

    /// A yellow line.
    pub fn warn(&mut self, text: &str) -> io::Result<()> {
        self.colored(YELLOW, text)
    }

    /// A red line (still written to the same stream, exactly like bash).
    pub fn err(&mut self, text: &str) -> io::Result<()> {
        self.colored(RED, text)
    }

    /// A bold section title preceded by an empty line.
    pub fn hdr(&mut self, title: &str) -> io::Result<()> {
        writeln!(self.out, "\n{BOLD}== {title} =={RESET}")
    }

    fn colored(&mut self, color: &str, text: &str) -> io::Result<()> {
        writeln!(self.out, "{color}{text}{RESET}")
    }

    /// Prints which env file and which parameters are in effect. It never prints
    /// MT_PASS - the output says `password ***`.
    pub fn show_env(&mut self, cfg: &Config) -> io::Result<()> {
        if cfg.found {
            writeln!(self.out, "   env file: {}", cfg.path)?;
        } else {
            self.warn(&format!(
                "   env file: {} not found - using built-in defaults (see .env.example)",
                cfg.path
            ))?;
        }
        writeln!(
            self.out,
            "   settings: {} (user {}, password ***) | LAN {} | tunnel gw {}",
            cfg.rest(),
            cfg.user,
            cfg.lan_subnet,
            cfg.tunnel_gw
        )?;
        writeln!(
            self.out,
            "             table {} | list {} | staging {} | refresh {}",
            cfg.table, cfg.dst_list, cfg.stage_list, cfg.sched_time
        )
    }
}

/// Renders a JSON value the way `print()` does in the python snippets of the bash
/// version: `None` for a missing value, numbers exactly as received. The goldens
/// depend on this formatting.
pub fn py(v: &Value) -> String {
    match v {
        Value::Null => "None".to_string(),
        Value::String(s) => s.clone(),
        Value::Bool(true) => "True".to_string(),
        Value::Bool(false) => "False".to_string(),
        Value::Number(n) => n.to_string(),
        Value::Array(items) => py_list_any(items),
        other => other.to_string(),
    }
}

/// Renders a list of strings like `print()` does: `['a', 'b']`.
pub fn py_list(items: &[String]) -> String {
    let parts: Vec<String> = items.iter().map(|s| format!("'{s}'")).collect();
    format!("[{}]", parts.join(", "))
}

fn py_list_any(items: &[Value]) -> String {
    let parts: Vec<String> = items
        .iter()
        .map(|v| match v {
            Value::String(s) => format!("'{s}'"),
            other => py(other),
        })
        .collect();
    format!("[{}]", parts.join(", "))
}

/// A string property of a decoded object, `""` when missing.
pub fn get_str(m: &Value, key: &str) -> String {
    match m.get(key) {
        Some(v) => py(v),
        None => String::new(),
    }
}

/// Cuts `s` to `n` characters - python's `s[:n]` counts characters, not bytes.
pub fn truncate(s: &str, n: usize) -> String {
    s.chars().take(n).collect()
}

fn io<T>(r: io::Result<T>) -> Result<T, String> {
    r.map_err(|e| e.to_string())
}

/// Prints the routing table, the default route of the tunnel table, the firewall
/// rules carrying the tag, the scripts/schedulers and the leftover files on the
/// router (bash: `show_objects`).
pub async fn objects(p: &mut Printer<'_>, src: &Client, cfg: &Config) -> Result<(), String> {
    io(p.hdr("Routing"))?;

    io(p.line("-- /routing table --"))?;
    let tables = src.list("/routing/table").await?;
    for t in &tables {
        io(p.line(&format!(
            "    {} fib={}",
            py(t.get("name").unwrap_or(&Value::Null)),
            py(t.get("fib").unwrap_or(&Value::Null))
        )))?;
    }

    io(p.line(&format!("-- default route in table {} --", cfg.table)))?;
    let routes = src
        .list(&format!("/ip/route?routing-table={}", cfg.table))
        .await?;
    for r in &routes {
        if get_str(r, "dst-address") == "0.0.0.0/0" {
            io(p.line(&format!(
                "    {} via {} active={}",
                get_str(r, "dst-address"),
                get_str(r, "gateway"),
                get_str(r, "active")
            )))?;
        }
    }

    io(p.line(&format!(
        "-- routes in main table via {} (must be 0) --",
        cfg.tunnel_gw
    )))?;
    let main_routes = src.list("/ip/route?routing-table=main").await?;
    let via_gw: Vec<&Value> = main_routes
        .iter()
        .filter(|r| get_str(r, "gateway") == cfg.tunnel_gw)
        .collect();
    io(p.line(&format!("    {} route(s)", via_gw.len())))?;
    for r in via_gw.iter().take(5) {
        io(p.line(&format!("       {}", get_str(r, "dst-address"))))?;
    }

    io(p.hdr(&format!("Firewall rules tagged '{}'", config::TAG)))?;
    for kind in ["mangle", "raw", "filter"] {
        io(p.line(&format!("-- {kind} --")))?;
        let rules = src.list(&format!("/ip/firewall/{kind}")).await?;
        for (i, r) in rules.iter().enumerate() {
            let comment = get_str(r, "comment");
            if !comment.contains(config::TAG) {
                continue;
            }
            // an empty routing mark prints as an empty field, hence the double space
            io(p.line(&format!(
                "    {i} {} {} {} {} {comment}",
                py(r.get(".id").unwrap_or(&Value::Null)),
                get_str(r, "chain"),
                get_str(r, "action"),
                get_str(r, "new-routing-mark")
            )))?;
        }
    }

    io(p.hdr("Scripts and scheduler"))?;
    let scripts = src.list("/system/script").await?;
    for s in &scripts {
        let name = get_str(s, "name");
        if name.starts_with("vpn-") || name.starts_with("update-vpn") {
            io(p.line(&format!(
                "    {} runs={} src-bytes={}",
                name,
                py(s.get("run-count").unwrap_or(&Value::Null)),
                get_str(s, "source").chars().count()
            )))?;
        }
    }

    let schedulers = src.list("/system/scheduler").await?;
    for s in &schedulers {
        let name = get_str(s, "name");
        if name.contains("vpn") {
            io(p.line(&format!(
                "    {} start={} interval={} event={}",
                name,
                py(s.get("start-time").unwrap_or(&Value::Null)),
                py(s.get("interval").unwrap_or(&Value::Null)),
                py(s.get("on-event").unwrap_or(&Value::Null))
            )))?;
        }
    }

    io(p.line("-- leftover vpn files on the router --"))?;
    let files = src.list("/file").await?;
    let names: Vec<String> = files
        .iter()
        .map(|f| get_str(f, "name"))
        .filter(|n| n.contains("vpn"))
        .collect();
    io(p.line(&format!("    {} file(s) {}", names.len(), py_list(&names))))
}

/// Prints the sizes of the address lists the caller names: the managed lists come
/// from `routing.yml`, the legacy names from `routing::LEGACY_LISTS`.
pub async fn lists(p: &mut Printer<'_>, src: &Client, names: &[String]) -> Result<(), String> {
    io(p.hdr("Address lists"))?;
    for name in names {
        let n = src
            .count(&format!("/ip/firewall/address-list?list={name}"))
            .await?;
        io(p.line(&format!("   {name:<16} {n}")))?;
    }
    Ok(())
}

/// Prints the router log lines whose message starts with `prefix` (bash:
/// `show_log`, called as `show_log_tail` with `"vpn-"`). The message is cut to
/// 180 characters and newlines are replaced by spaces.
pub async fn log_tail(p: &mut Printer<'_>, src: &Client, prefix: &str) -> Result<(), String> {
    io(p.hdr(&format!("Router log ({prefix}*)")))?;
    let entries = src.list("/log").await?;
    for e in &entries {
        let msg = get_str(e, "message");
        if !msg.starts_with(prefix) {
            continue;
        }
        let msg = truncate(&msg, 180).replace('\n', " ");
        io(p.line(&format!(
            "    {} {msg}",
            py(e.get("time").unwrap_or(&Value::Null))
        )))?;
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn values_are_rendered_like_python_print() {
        assert_eq!(py(&Value::Null), "None");
        assert_eq!(py(&json!("vpn")), "vpn");
        assert_eq!(py(&json!(true)), "True");
        assert_eq!(py(&json!(false)), "False");
        assert_eq!(py(&json!(7)), "7");
        assert_eq!(py(&json!(1.5)), "1.5");
        assert_eq!(py(&json!(["a", 1])), "['a', 1]");
    }

    #[test]
    fn lists_and_truncation() {
        assert_eq!(py_list(&[]), "[]");
        assert_eq!(py_list(&["a".to_string(), "b".to_string()]), "['a', 'b']");
        assert_eq!(truncate("abcdef", 3), "abc");
        assert_eq!(truncate("abc", 10), "abc");
        assert_eq!(truncate("абвгд", 2), "аб");
    }

    #[test]
    fn env_block_masks_the_password_and_reports_a_missing_file() {
        let mut buf: Vec<u8> = Vec::new();
        {
            let mut p = Printer::new(&mut buf);
            let mut cfg = Config::default_with_path("/tmp/.env");
            cfg.user = "admin".into();
            cfg.pass = "secret".into();
            p.show_env(&cfg).unwrap();
        }
        let out = String::from_utf8(buf).unwrap();
        assert!(out.contains("/tmp/.env not found - using built-in defaults"));
        assert!(out.contains("password ***"));
        assert!(!out.contains("secret"));
        assert!(out.contains("table vpn | list vpn-dst | staging vpn-stage | refresh 04:30:00"));
    }
}
