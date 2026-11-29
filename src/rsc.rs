//! The RouterOS scripts the tool pushes to the router.
//!
//! The texts are embedded verbatim from `assets/rsc/*.rsc`. They hold no routed
//! resources: the address lists, sources, hostnames and wildcard zones are
//! placeholders (`{{LISTS}}`, `{{SRCS}}`, `{{HOSTS}}`, `{{WILD}}`,
//! `{{APPLY_LISTS}}`, `{{CLEANUP_LISTS}}`) that are filled from `routing.yml` on
//! every push. `{{APPLY_LISTS}}` is the list of service address lists and is used
//! by all three refresh stages. The `.env` parameters (LAN/GW/TBL/DST/STAGE,
//! scheduler times) are substituted in the same pass. Everything else - including
//! the comments that document RouterOS quirks - stays as it is: those workarounds
//! are what makes the scripts work on the router.

use crate::config::{self, Config};
use crate::routing::{self, Routing};

/// The embedded scripts in the order they are pushed by `--setup`.
pub const NAMES: [&str; 5] = [
    config::SETUP_SCRIPT,
    config::UPDATE_SCRIPT,
    config::APPLY_SCRIPT,
    config::DST_SCRIPT,
    config::SYNC_SCRIPT,
];

fn template(name: &str) -> Option<&'static str> {
    match name {
        config::SETUP_SCRIPT => Some(include_str!("../assets/rsc/vpn-setup.rsc")),
        config::UPDATE_SCRIPT => Some(include_str!("../assets/rsc/vpn-ips-update.rsc")),
        config::APPLY_SCRIPT => Some(include_str!("../assets/rsc/vpn-ips-apply.rsc")),
        config::DST_SCRIPT => Some(include_str!("../assets/rsc/vpn-dst-build.rsc")),
        config::SYNC_SCRIPT => Some(include_str!("../assets/rsc/vpn-host-sync.rsc")),
        config::CLEANUP_SCRIPT => Some(include_str!("../assets/rsc/vpn-cleanup.rsc")),
        _ => None,
    }
}

/// Returns the given script with the routed resources from `routing.yml` and the
/// stand parameters of `cfg` substituted, and CR stripped. The result keeps the
/// trailing newline of the source text.
pub fn render(name: &str, cfg: &Config, routes: &Routing) -> Result<String, String> {
    let raw = template(name).ok_or_else(|| format!("unknown RouterOS script {name:?}"))?;
    let text = render_text(raw, cfg, routes);
    if let Some(left) = find_placeholder(&text) {
        return Err(format!(
            "{name}: template placeholder {left} was not substituted"
        ));
    }
    Ok(text)
}

/// Applies the parameter substitutions to the template first and fills the
/// resource placeholders afterwards: the arrays come from `routing.yml` verbatim
/// and must not be rewritten by the `.env` replacement pass.
fn render_text(raw: &str, cfg: &Config, routes: &Routing) -> String {
    let stripped = raw.replace('\r', "");
    let mut text = stripped
        .split('\n')
        .map(|line| render_line(line, cfg))
        .collect::<Vec<_>>()
        .join("\n");
    text = text.replace("{{LISTS}}", &list_literal(&managed_lists(cfg, routes)));
    text = text.replace("{{SRCS}}", &list_literal(&routes.sources()));
    text = text.replace("{{HOSTS}}", &list_literal(&routes.hosts()));
    text = text.replace("{{WILD}}", &list_literal(&routes.wildcards()));
    text = text.replace("{{APPLY_LISTS}}", &list_literal(&routes.service_lists()));
    text = text.replace(
        "{{CLEANUP_LISTS}}",
        &list_literal(&cleanup_lists(cfg, routes)),
    );
    text
}

/// Every list `vpn-setup` clears: the service lists from `routing.yml` plus the
/// union and staging lists of the stand.
fn managed_lists(cfg: &Config, routes: &Routing) -> Vec<String> {
    let mut out = routes.service_lists();
    out.push(cfg.dst_list.clone());
    out.push(cfg.stage_list.clone());
    out
}

/// `managed_lists` plus the legacy names of the earlier attempts.
fn cleanup_lists(cfg: &Config, routes: &Routing) -> Vec<String> {
    let mut out = managed_lists(cfg, routes);
    out.extend(routing::LEGACY_LISTS.iter().map(|s| s.to_string()));
    out
}

/// Renders a RouterOS array literal: `{"a";"b";"c"}`. The values are validated
/// by `routing::Routing::validate` (no quotes or backslashes in sources,
/// hostnames, wildcards and list names); escaping here is only a safety net.
fn list_literal(items: &[String]) -> String {
    let quoted: Vec<String> = items.iter().map(|s| quote(s)).collect();
    format!("{{{}}}", quoted.join(";"))
}

/// Renders a RouterOS string literal.
fn quote(s: &str) -> String {
    format!("\"{}\"", s.replace('\\', "\\\\").replace('"', "\\\""))
}

/// The eleven substitutions of the bash `sync_params`, in the same order: the
/// specific `:local X` lines first, then the global replacements. The order
/// matters - the `:local DST` line is rewritten before the generic `vpn-dst`
/// sweep, otherwise the value would be substituted twice.
fn render_line(line: &str, cfg: &Config) -> String {
    let mut line = replace_quoted(line, "LAN", &cfg.lan_subnet);
    line = replace_quoted(&line, "GW", &cfg.tunnel_gw);
    line = replace_quoted(&line, "TBL", &cfg.table);
    line = replace_quoted(&line, "DST", &cfg.dst_list);
    line = replace_quoted(&line, "STAGE", &cfg.stage_list);
    line = line.replace("vpn-dst", &cfg.dst_list);
    line = line.replace("vpn-stage", &cfg.stage_list);
    line = line.replace(
        "routing-table=\"vpn\"",
        &format!("routing-table=\"{}\"", cfg.table),
    );
    line = line.replace("name=\"vpn\"", &format!("name=\"{}\"", cfg.table));
    line = replace_first_start_time(&line, &cfg.sched_time);
    line.replace("interval=5m", &format!("interval={}", cfg.sync_interval))
}

/// Rewrites `:local <name><spaces>"...""` keeping the prefix (sed: `\1"value"`).
/// The value is written literally, so `$` and `&` inside it are not interpreted.
fn replace_quoted(line: &str, name: &str, value: &str) -> String {
    let Some(rest) = line.strip_prefix(":local ") else {
        return line.to_string();
    };
    let Some(after_name) = rest.strip_prefix(name) else {
        return line.to_string();
    };
    let ws = after_name.len() - after_name.trim_start_matches([' ', '\t']).len();
    let after_ws = &after_name[ws..];
    if !after_ws.starts_with('"') {
        return line.to_string();
    }
    let Some(end) = after_ws.rfind('"') else {
        return line.to_string();
    };
    if end == 0 {
        return line.to_string();
    }
    format!(
        ":local {name}{}\"{value}\"{}",
        &after_name[..ws],
        &after_ws[end + 1..]
    )
}

/// Replaces the first `start-time=HH:MM[:SS]` (sed expression without the `g`
/// flag).
fn replace_first_start_time(line: &str, value: &str) -> String {
    let Some(at) = line.find("start-time=") else {
        return line.to_string();
    };
    let head = &line[..at + "start-time=".len()];
    let tail = &line[at + "start-time=".len()..];
    let end = tail
        .char_indices()
        .find(|(_, c)| !(c.is_ascii_digit() || *c == ':'))
        .map(|(i, _)| i)
        .unwrap_or(tail.len());
    format!("{head}{value}{}", &tail[end..])
}

/// Finds an unsubstituted `{{NAME}}` marker.
fn find_placeholder(text: &str) -> Option<String> {
    let bytes = text.as_bytes();
    let mut i = 0;
    while i + 3 < bytes.len() {
        if bytes[i] == b'{' && bytes[i + 1] == b'{' {
            if let Some(end) = text[i + 2..].find("}}") {
                let name = &text[i + 2..i + 2 + end];
                if !name.is_empty() && name.chars().all(|c| c.is_ascii_uppercase() || c == '_') {
                    return Some(format!("{{{{{name}}}}}"));
                }
            }
        }
        i += 1;
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::routing::{Router, Schedule, Service, Test};

    fn stand_config() -> Config {
        let mut cfg = Config::default_with_path("/tmp/.env");
        cfg.user = "admin".into();
        cfg.pass = "admin".into();
        cfg
    }

    fn test_routing() -> Routing {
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
            services: vec![
                Service {
                    name: "first".into(),
                    list: "vpn-first".into(),
                    sources: vec!["https://example.com/first.txt".into()],
                    hosts: vec!["first.example.com".into()],
                    wildcards: vec!["*.first.example.com".into()],
                },
                Service {
                    name: "second".into(),
                    list: "vpn-second".into(),
                    sources: vec!["https://example.com/second.txt".into()],
                    hosts: vec!["second.example.com".into()],
                    wildcards: vec![],
                },
            ],
            tests: vec![Test {
                name: "first".into(),
                url: "https://example.com/robots.txt".into(),
                marker: String::new(),
                min_size: 10,
                codes: vec![],
            }],
            path: String::new(),
        }
    }

    #[test]
    fn line_endings_are_normalised() {
        let text = render_text(
            ":local LAN \"x\"\r\n# vpn-dst\r\n",
            &stand_config(),
            &test_routing(),
        );
        assert!(!text.contains('\r'));
    }

    #[test]
    fn parameters_are_substituted() {
        let mut cfg = stand_config();
        cfg.lan_subnet = "10.99.0.0/24".into();
        cfg.tunnel_gw = "10.99.0.254".into();
        cfg.table = "tbl-test".into();
        cfg.dst_list = "dst-test".into();
        cfg.stage_list = "stage-test".into();
        cfg.sched_time = "05:15:00".into();
        cfg.sync_interval = "7m".into();

        let cases: [(&str, &str); 12] = [
            (
                ":local LAN \"192.168.88.0/24\"",
                ":local LAN \"10.99.0.0/24\"",
            ),
            (
                ":local GW  \"192.168.88.186\"",
                ":local GW  \"10.99.0.254\"",
            ),
            (":local TBL \"vpn\"", ":local TBL \"tbl-test\""),
            (":local DST   \"vpn-dst\"", ":local DST   \"dst-test\""),
            (":local STAGE \"vpn-stage\"", ":local STAGE \"stage-test\""),
            ("add list=vpn-stage", "add list=stage-test"),
            (
                "find where routing-table=\"vpn\"",
                "find where routing-table=\"tbl-test\"",
            ),
            (
                "remove [find where name=\"vpn\"]",
                "remove [find where name=\"tbl-test\"]",
            ),
            (
                "interval=1d start-time=04:30:00",
                "interval=1d start-time=05:15:00",
            ),
            ("interval=5m", "interval=7m"),
            (
                "# vpn-dst is the union list",
                "# dst-test is the union list",
            ),
            (":local FN \"vpn-dl.txt\"", ":local FN \"vpn-dl.txt\""),
        ];
        for (input, want) in cases {
            assert_eq!(render_line(input, &cfg), want, "input {input:?}");
        }
    }

    #[test]
    fn resource_arrays_come_from_the_configuration() {
        let cfg = stand_config();
        let routes = test_routing();

        let setup = render(config::SETUP_SCRIPT, &cfg, &routes).unwrap();
        assert!(
            setup.contains(":local LISTS {\"vpn-first\";\"vpn-second\";\"vpn-dst\";\"vpn-stage\"}")
        );

        let update = render(config::UPDATE_SCRIPT, &cfg, &routes).unwrap();
        assert!(update.contains(":local LISTS {\"vpn-first\";\"vpn-second\"}"));
        assert!(update.contains(
            ":local SRCS {\"vpn-first|https://example.com/first.txt\";\"vpn-second|https://example.com/second.txt\"}"
        ));
        assert!(update.contains(
            ":local HOSTS {\"vpn-first|first.example.com\";\"vpn-first|*.first.example.com\";\"vpn-second|second.example.com\"}"
        ));

        let apply = render(config::APPLY_SCRIPT, &cfg, &routes).unwrap();
        assert!(apply.contains(":local LISTS {\"vpn-first\";\"vpn-second\"}"));

        let dst = render(config::DST_SCRIPT, &cfg, &routes).unwrap();
        assert!(dst.contains(":local LISTS {\"vpn-first\";\"vpn-second\"}"));
        assert!(dst.contains("comment=\"AUTO:vpn-dst\""));

        let sync = render(config::SYNC_SCRIPT, &cfg, &routes).unwrap();
        assert!(sync.contains(":local WILD {\"vpn-first|*.first.example.com\"}"));

        let cleanup = render(config::CLEANUP_SCRIPT, &cfg, &routes).unwrap();
        assert!(
            cleanup.contains("\"vpn-first\";\"vpn-second\";\"vpn-dst\";\"vpn-stage\";\"toVPN\"")
        );

        for (name, text) in [
            ("setup", &setup),
            ("update", &update),
            ("apply", &apply),
            ("dst", &dst),
            ("sync", &sync),
            ("cleanup", &cleanup),
        ] {
            assert!(
                find_placeholder(text).is_none(),
                "{name} still has a placeholder"
            );
        }
    }

    #[test]
    fn unknown_script_names_are_rejected() {
        let err = render("no-such-script", &stand_config(), &test_routing()).unwrap_err();
        assert!(err.contains("unknown RouterOS script"));
    }

    #[test]
    fn resource_names_are_kept_verbatim() {
        let mut routes = test_routing();
        routes.services[0].list = "vpn-stage-extra".into();
        routes.services[0].hosts = vec!["vpn-dst.example.com".into()];
        let text = render(config::UPDATE_SCRIPT, &stand_config(), &routes).unwrap();
        assert!(text.contains("\"vpn-stage-extra|https://example.com/first.txt\""));
        assert!(text.contains("\"vpn-stage-extra|vpn-dst.example.com\""));
    }
}
