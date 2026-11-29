//! `--test`: the acceptance checks from `routing.yml` (`tests:`), run from this
//! host (bash: `main_test`). The number of failed checks is the exit code.

use std::time::Duration;

use reqwest::header::USER_AGENT;

use crate::net::{self, Prefix};
use crate::report::Printer;
use crate::ros::Client;
use crate::routing;

use super::{Ctx, Error};

/// What the bash version sends (`curl -A`).
const USER_AGENT_VALUE: &str = "Mozilla/5.0 (Windows NT 10.0; Win64; x64)";

pub async fn test(p: &mut Printer<'_>, ctx: &Ctx) -> Result<usize, Error> {
    let client = ctx.client();
    let dst = load_dst(&client, &ctx.cfg.dst_list).await?;

    p.hdr("Tunnel destination list")?;
    p.line(&format!("   vpn-dst entries: {}", dst.len()))?;
    p.hdr("Acceptance tests (https from this host)")?;

    let http = reqwest::Client::builder()
        .redirect(reqwest::redirect::Policy::none())
        .pool_max_idle_per_host(0)
        .build()
        .map_err(|e| e.to_string())?;

    let mut fails = 0;
    for check in &ctx.routes.tests {
        if !run_test(p, &http, &dst, check).await? {
            fails += 1;
        }
    }
    p.line("")?;
    if fails == 0 {
        p.ok("all acceptance tests PASSED")?;
    } else {
        p.err(&format!("{fails} acceptance test(s) FAILED"))?;
    }
    Ok(fails)
}

/// Reads the union address list (bash: `load_dst`). A bare address means `/32`:
/// RouterOS stores a single-host entry without the mask.
async fn load_dst(client: &Client, list: &str) -> Result<Vec<Prefix>, Error> {
    let entries = client
        .list(&format!("/ip/firewall/address-list?list={list}"))
        .await?;
    let mut prefixes = Vec::with_capacity(entries.len());
    for entry in &entries {
        let s = crate::report::get_str(entry, "address");
        if s.is_empty() {
            continue;
        }
        if let Some(p) = net::parse_prefix_or_host(&s) {
            prefixes.push(p);
        }
    }
    Ok(prefixes)
}

/// Performs one configured check and prints the bash line:
/// `PASS https://… 200 871440 B 74.125.131.198 in vpn-dst marker ok`.
async fn run_test(
    p: &mut Printer<'_>,
    http: &reqwest::Client,
    dst: &[Prefix],
    check: &routing::Test,
) -> Result<bool, Error> {
    let fetched = fetch(http, &check.url).await;

    let mut reasons: Vec<String> = Vec::new();
    let code = fetched.code;
    let codes = check.accepted_codes();
    if !codes.contains(&code) {
        reasons.push(format!("http-{code}"));
    }
    if (fetched.size as i64) < check.min_size {
        reasons.push(format!("size<{}", check.min_size));
    }

    let mut marker = String::new();
    if !check.marker.is_empty() {
        let body = String::from_utf8_lossy(&fetched.body).to_lowercase();
        if body.contains(&check.marker.to_lowercase()) {
            marker = "marker ok".to_string();
        } else {
            marker = "marker MISSING".to_string();
            reasons.push("marker".to_string());
        }
    }

    let mut tunnel = "no remote ip".to_string();
    if !fetched.ip.is_empty() && fetched.ip != "0.0.0.0" {
        if ip_in_dst(dst, &fetched.ip) {
            tunnel = "in vpn-dst".to_string();
        } else {
            tunnel = "NOT in vpn-dst".to_string();
            reasons.push("not-tunnelled".to_string());
        }
    } else {
        reasons.push("no-ip".to_string());
    }

    let (verdict, suffix) = if reasons.is_empty() {
        ("PASS", String::new())
    } else {
        ("FAIL", format!(" [{}]", reasons.join(" ")))
    };

    p.line(&format!(
        "   {verdict:<4} {:<52} {code:<4} {:>8} B  {:<15} {tunnel:<14} {marker}{suffix}",
        check.url, fetched.size, fetched.ip
    ))?;
    Ok(verdict == "PASS")
}

/// Whether `ip` is covered by the union list.
fn ip_in_dst(dst: &[Prefix], ip: &str) -> bool {
    let Ok(addr) = ip.parse::<std::net::IpAddr>() else {
        return false;
    };
    dst.iter().any(|p| p.contains(addr))
}

struct Fetched {
    /// `"000"` on a transport error, like curl.
    code: String,
    size: usize,
    ip: String,
    body: Vec<u8>,
}

/// Performs the request and returns what bash takes from curl: the HTTP code, the
/// body size and the remote IP. Redirects are not followed (curl without `-L`).
async fn fetch(http: &reqwest::Client, url: &str) -> Fetched {
    let empty = Fetched {
        code: "000".to_string(),
        size: 0,
        ip: String::new(),
        body: Vec::new(),
    };
    let Ok(resp) = http
        .get(url)
        .header(USER_AGENT, USER_AGENT_VALUE)
        .timeout(Duration::from_secs(40)) // curl: --max-time 40
        .send()
        .await
    else {
        return empty;
    };
    let code = resp.status().as_u16().to_string();
    let ip = resp
        .remote_addr()
        .map(|addr| addr.ip().to_string())
        .unwrap_or_default();
    match resp.bytes().await {
        Ok(body) => Fetched {
            code,
            size: body.len(),
            ip,
            body: body.to_vec(),
        },
        Err(_) => Fetched {
            code,
            size: 0,
            ip,
            body: Vec::new(),
        },
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn containment_uses_the_prefixes_of_the_list() {
        let dst = vec![
            Prefix::parse("74.125.0.0/16").unwrap(),
            net::parse_prefix_or_host("104.18.22.157").unwrap(),
        ];
        assert!(ip_in_dst(&dst, "74.125.131.198"));
        assert!(ip_in_dst(&dst, "104.18.22.157"));
        assert!(!ip_in_dst(&dst, "8.8.8.8"));
        assert!(!ip_in_dst(&dst, "not-an-ip"));
    }
}
