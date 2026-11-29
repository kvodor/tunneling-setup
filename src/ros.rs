//! A minimal RouterOS REST API client, Tokio/reqwest based.
//!
//! HTTP Basic auth, JSON bodies and short per-request timeouts: 30 s for GET,
//! 120 s for pushing or running a script (the router itself kills a script started
//! through the API after 60 s) and 60 s for DELETE. RouterOS reports errors of such
//! a script in the response body, so the body is kept in the returned error and
//! inspected where that matters.

use std::io::Write;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use reqwest::{Method, StatusCode};
use serde_json::{json, Value};

use crate::config::Config;
use crate::sha256;

/// Values pushed together with every script.
pub const POLICY: &str = "ftp,read,write,policy,test";
pub const MANAGED_COMMENT: &str = "vpn-tunnel: managed by mikrotik-routing";

/// Records the state-changing requests a mode would send (`--dry-run`) instead of
/// sending them.
pub struct Planner {
    out: Mutex<Box<dyn Write + Send>>,
    count: AtomicUsize,
}

impl Planner {
    pub fn new(out: Box<dyn Write + Send>) -> Arc<Self> {
        Arc::new(Planner {
            out: Mutex::new(out),
            count: AtomicUsize::new(0),
        })
    }

    fn plan(&self, method: &str, path: &str, body: Option<&[u8]>) {
        self.count.fetch_add(1, Ordering::SeqCst);
        let mut out = self.out.lock().unwrap();
        let _ = writeln!(out, "{method} {path} digest={}", digest(body));
        let _ = out.flush();
    }

    /// How many requests were planned.
    pub fn count(&self) -> usize {
        self.count.load(Ordering::SeqCst)
    }
}

/// Talks to the RouterOS REST API (bash: api_get / api_send / api_del).
pub struct Client {
    base: String,
    user: String,
    pass: String,
    http: reqwest::Client,
    get_timeout: Duration,
    send_timeout: Duration,
    delete_timeout: Duration,
    retry_delay: Duration,
    plan: Option<Arc<Planner>>,
}

/// The slice of `/system/resource` that the preflight prints.
pub struct Resource {
    pub board_name: String,
    pub version: String,
    pub uptime: String,
}

impl Client {
    /// A client for the stand described by `cfg`.
    pub fn new(cfg: &Config, plan: Option<Arc<Planner>>) -> Client {
        let http = reqwest::Client::builder()
            .build()
            .expect("a plain reqwest client is always constructible");
        Client {
            base: cfg.rest(),
            user: cfg.user.clone(),
            pass: cfg.pass.clone(),
            http,
            get_timeout: Duration::from_secs(30),
            send_timeout: Duration::from_secs(120),
            delete_timeout: Duration::from_secs(60),
            retry_delay: Duration::from_secs(2),
            plan,
        }
    }

    /// Performs one HTTP request and returns the status and the body. Only
    /// transport failures are errors here: RouterOS puts the reason into the body
    /// even for a 4xx answer, and the run caller has to read it.
    async fn request(
        &self,
        method: Method,
        path: &str,
        body: Option<Vec<u8>>,
        timeout: Duration,
    ) -> Result<(u16, Vec<u8>), String> {
        // Dry run: plan the request instead of sending it. The synthetic success
        // keeps the mode going, so the whole plan is printed in one go.
        if let Some(plan) = &self.plan {
            if method != Method::GET {
                plan.plan(method.as_str(), path, body.as_deref());
                return Ok((200, b"[]".to_vec()));
            }
        }

        let url = format!("{}{}", self.base, path);
        let mut req = self
            .http
            .request(method.clone(), &url)
            .basic_auth(&self.user, Some(&self.pass))
            .timeout(timeout);
        if let Some(payload) = body {
            req = req
                .header(reqwest::header::CONTENT_TYPE, "application/json")
                .body(payload);
        }
        let resp = req
            .send()
            .await
            .map_err(|e| format!("{} {path}: {e}", method.as_str()))?;
        let status = resp.status().as_u16();
        let data = resp
            .bytes()
            .await
            .map_err(|e| format!("{} {path}: {e}", method.as_str()))?
            .to_vec();
        Ok((status, data))
    }

    /// A GET request (bash: api_get) with the GET timeout; a non-2xx answer is an
    /// error.
    pub async fn get(&self, path: &str) -> Result<Vec<u8>, String> {
        self.do_request(Method::GET, path, None, self.get_timeout)
            .await
    }

    async fn do_request(
        &self,
        method: Method,
        path: &str,
        body: Option<Vec<u8>>,
        timeout: Duration,
    ) -> Result<Vec<u8>, String> {
        let (status, data) = self.request(method.clone(), path, body, timeout).await?;
        if !(200..=299).contains(&status) {
            return Err(format!(
                "{} {path}: {status} {}: {}",
                method.as_str(),
                reason(status),
                String::from_utf8_lossy(&data).trim()
            ));
        }
        Ok(data)
    }

    /// A request with a JSON body (bash: api_send for PUT/PATCH).
    pub async fn send(&self, method: Method, path: &str, body: Value) -> Result<(), String> {
        let payload = encode(&body);
        self.do_request(method, path, Some(payload), self.send_timeout)
            .await
            .map(|_| ())
    }

    /// Removes an object (bash: api_del, curl -m 60).
    pub async fn delete(&self, path: &str) -> Result<(), String> {
        self.do_request(Method::DELETE, path, None, self.delete_timeout)
            .await
            .map(|_| ())
    }
}

fn reason(status: u16) -> &'static str {
    StatusCode::from_u16(status)
        .ok()
        .and_then(|s| s.canonical_reason())
        .unwrap_or("")
}

impl Client {
    /// A menu as a list of objects. RouterOS answers a menu with a JSON array; a
    /// single object is wrapped into a one-element list.
    pub async fn list(&self, path: &str) -> Result<Vec<Value>, String> {
        let data = self.get(path).await?;
        decode_list(&data)
    }

    /// The number of entries of a menu (bash: `list_size`).
    pub async fn count(&self, path: &str) -> Result<usize, String> {
        Ok(self.list(path).await?.len())
    }

    /// Reads `/system/resource` (the preflight prints board-name, version and
    /// uptime; a missing value prints as `None`, like python's `d.get`).
    pub async fn system_resource(&self) -> Result<Resource, String> {
        let data = self.get("/system/resource").await?;
        let value: Value = serde_json::from_slice(data.trim_ascii())
            .map_err(|e| format!("GET /system/resource: invalid JSON: {e}"))?;
        let prop = |key: &str| match value.get(key) {
            Some(Value::String(s)) => s.clone(),
            Some(other) => crate::report::py(other),
            None => "None".to_string(),
        };
        Ok(Resource {
            board_name: prop("board-name"),
            version: prop("version"),
            uptime: prop("uptime"),
        })
    }

    /// The `.id` of a RouterOS script, or `""` when it does not exist (bash:
    /// `script_id`).
    pub async fn script_id(&self, name: &str) -> Result<String, String> {
        let list = self.list(&format!("/system/script?name={name}")).await?;
        Ok(list
            .first()
            .map(|s| crate::report::get_str(s, ".id"))
            .unwrap_or_default())
    }

    /// Uploads a script, replacing the stored text (bash: `push_script`), and
    /// reports whether the script was created.
    pub async fn push_script(&self, name: &str, source: &str) -> Result<bool, String> {
        let id = self.script_id(name).await?;
        let payload = json!({
            "name": name,
            "source": source.replace('\r', ""),
            "policy": POLICY,
            "comment": MANAGED_COMMENT,
        });
        if id.is_empty() {
            self.send(Method::PUT, "/system/script", payload).await?;
            Ok(true)
        } else {
            self.send(Method::PATCH, &format!("/system/script/{id}"), payload)
                .await?;
            Ok(false)
        }
    }

    /// Starts a RouterOS script and waits for it to finish (bash: `run_script`).
    ///
    /// The body of the answer decides, not the HTTP status: RouterOS reports a
    /// failing script there. A transient 404 right after the script was replaced is
    /// retried once by name - nothing of the script ran in that case - and the
    /// caller learns about it through the `true` result so it can print the bash
    /// warning.
    pub async fn run_script(&self, name: &str) -> Result<bool, String> {
        let mut id = self.script_id(name).await?;
        if id.is_empty() {
            id = name.to_string();
        }
        let body = self.run_once(&id, name).await?;
        if !has_api_error(&body) {
            return Ok(false);
        }
        if !is_script_not_found(&body) {
            return Err(run_error(name, &body));
        }
        tokio::time::sleep(self.retry_delay).await;
        let body = self.run_once(name, name).await?;
        if !has_api_error(&body) {
            return Ok(true);
        }
        Err(run_error(name, &body))
    }

    async fn run_once(&self, number: &str, name: &str) -> Result<Vec<u8>, String> {
        let payload = encode(&json!({ "number": number }));
        let (_, body) = self
            .request(
                Method::POST,
                "/system/script/run",
                Some(payload),
                self.send_timeout,
            )
            .await
            .map_err(|e| format!("RouterOS script '{name}' failed: {e}"))?;
        Ok(body)
    }
}

fn run_error(name: &str, body: &[u8]) -> String {
    format!(
        "RouterOS script '{name}' failed: {}",
        String::from_utf8_lossy(body).trim()
    )
}

/// Reports whether the body carries a RouterOS error (bash: `grep '"error"'`).
fn has_api_error(body: &[u8]) -> bool {
    body.windows(7).any(|w| w == b"\"error\"")
}

/// Recognises the transient 404 of a just-replaced script (bash:
/// `grep -E '"error":404|script not found'`).
fn is_script_not_found(body: &[u8]) -> bool {
    let text = String::from_utf8_lossy(body);
    text.contains("\"error\":404") || text.contains("script not found")
}

/// Decodes a menu answer.
fn decode_list(data: &[u8]) -> Result<Vec<Value>, String> {
    let trimmed = data.trim_ascii();
    if trimmed.is_empty() {
        return Ok(Vec::new());
    }
    let value: Value =
        serde_json::from_slice(trimmed).map_err(|e| format!("invalid JSON in the answer: {e}"))?;
    match value {
        Value::Array(items) => Ok(items),
        other @ Value::Object(_) => Ok(vec![other]),
        other => Err(format!("unexpected JSON answer: {other}")),
    }
}

/// Marshals a payload compactly; the map keys are sorted, which keeps the
/// `--dry-run` digests stable between runs.
fn encode(body: &Value) -> Vec<u8> {
    serde_json::to_vec(body).unwrap_or_default()
}

/// Renders a payload as a short canonical digest: the JSON is parsed and
/// re-encoded, so two implementations that build the same object with different
/// spacing get the same value.
pub fn digest(body: Option<&[u8]>) -> String {
    let Some(body) = body else {
        return "-".to_string();
    };
    let canon = match serde_json::from_slice::<Value>(body) {
        Ok(v) => serde_json::to_vec(&v).unwrap_or_else(|_| body.to_vec()),
        Err(_) => body.to_vec(),
    };
    sha256::hex_prefix(&sha256::digest(canon.trim_ascii()), 6)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::test_server::{router_like, FakeServer};
    use std::sync::{Arc, Mutex};

    fn cfg(host: &str) -> Config {
        let mut cfg = Config::default_with_path("/tmp/.env");
        cfg.host = host.to_string();
        cfg.user = "admin".into();
        cfg.pass = "admin".into();
        cfg
    }

    /// `Basic base64("admin:admin")`.
    fn basic_auth() -> String {
        const TABLE: &[u8] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
        let input = b"admin:admin";
        let mut out = String::new();
        for chunk in input.chunks(3) {
            let b = [
                chunk[0],
                *chunk.get(1).unwrap_or(&0),
                *chunk.get(2).unwrap_or(&0),
            ];
            let n = (u32::from(b[0]) << 16) | (u32::from(b[1]) << 8) | u32::from(b[2]);
            out.push(TABLE[(n >> 18) as usize & 63] as char);
            out.push(TABLE[(n >> 12) as usize & 63] as char);
            out.push(if chunk.len() > 1 {
                TABLE[(n >> 6) as usize & 63] as char
            } else {
                '='
            });
            out.push(if chunk.len() > 2 {
                TABLE[n as usize & 63] as char
            } else {
                '='
            });
        }
        format!("Basic {out}")
    }

    #[tokio::test]
    async fn menu_reads_use_basic_auth() {
        let server = FakeServer::spawn(router_like()).await;
        let client = Client::new(&cfg(&server.host), None);

        let tables = client.list("/routing/table").await.unwrap();
        assert_eq!(tables.len(), 2);
        assert_eq!(client.count("/routing/table").await.unwrap(), 2);

        let calls = server.snapshot();
        assert_eq!(calls[0].method, "GET");
        assert_eq!(calls[0].uri, "/rest/routing/table");
        assert_eq!(calls[0].authorization, basic_auth());
    }

    #[tokio::test]
    async fn non_2xx_answers_keep_the_body_in_the_error() {
        let server = FakeServer::spawn(Arc::new(|_: &crate::test_server::Call| {
            (
                400,
                r#"{"error":400,"detail":"Session closed"}"#.to_string(),
            )
        }))
        .await;
        let client = Client::new(&cfg(&server.host), None);

        let err = client.get("/system/resource").await.unwrap_err();
        assert!(err.contains("400 Bad Request"), "{err}");
        assert!(err.contains("Session closed"), "{err}");
    }

    #[tokio::test]
    async fn a_missing_script_is_created_with_put() {
        let server = FakeServer::spawn(Arc::new(|_: &crate::test_server::Call| {
            (200, "[]".to_string())
        }))
        .await;
        let client = Client::new(&cfg(&server.host), None);

        let created = client
            .push_script("vpn-probe", "line1\r\nline2\n")
            .await
            .unwrap();
        assert!(created);
        let calls = server.snapshot();
        let put = calls.iter().find(|c| c.method == "PUT").expect("PUT");
        assert_eq!(put.uri, "/rest/system/script");
        assert!(put.body.contains(r#""name":"vpn-probe""#), "{}", put.body);
        assert!(
            put.body.contains(r#""source":"line1\nline2\n""#),
            "{}",
            put.body
        );
        assert!(put
            .body
            .contains(r#""policy":"ftp,read,write,policy,test""#));
        assert!(put
            .body
            .contains(r#""comment":"vpn-tunnel: managed by mikrotik-routing""#));
    }

    #[tokio::test]
    async fn an_existing_script_is_updated_with_patch() {
        let server = FakeServer::spawn(Arc::new(|call: &crate::test_server::Call| {
            if call.uri.starts_with("/rest/system/script?name=") {
                (200, r#"[{".id":"*1"}]"#.to_string())
            } else {
                (200, "[]".to_string())
            }
        }))
        .await;
        let client = Client::new(&cfg(&server.host), None);

        let created = client.push_script("vpn-probe", "x").await.unwrap();
        assert!(!created);
        let patch = server
            .snapshot()
            .into_iter()
            .find(|c| c.method == "PATCH")
            .expect("PATCH");
        assert_eq!(patch.uri, "/rest/system/script/*1");
    }

    #[tokio::test]
    async fn a_failing_run_reports_the_body() {
        let server = FakeServer::spawn(Arc::new(|call: &crate::test_server::Call| {
            if call.uri == "/rest/system/script/run" {
                (
                    400,
                    r#"{"error":400,"detail":"Session closed"}"#.to_string(),
                )
            } else {
                (200, r#"[{".id":"*1"}]"#.to_string())
            }
        }))
        .await;
        let client = Client::new(&cfg(&server.host), None);

        let err = client.run_script("vpn-ips-update").await.unwrap_err();
        assert!(
            err.contains("RouterOS script 'vpn-ips-update' failed"),
            "{err}"
        );
        assert!(err.contains("Session closed"), "{err}");
    }

    #[tokio::test]
    async fn a_transient_404_is_retried_once() {
        let seen = Arc::new(Mutex::new(0));
        let counter = Arc::clone(&seen);
        let server = FakeServer::spawn(Arc::new(move |call: &crate::test_server::Call| {
            if call.uri == "/rest/system/script/run" {
                let mut n = counter.lock().unwrap();
                *n += 1;
                if *n == 1 {
                    return (
                        404,
                        r#"{"error":404,"message":"script not found"}"#.to_string(),
                    );
                }
            }
            (200, "[]".to_string())
        }))
        .await;
        let client = Client::new(&cfg(&server.host), None);

        let retried = client.run_script("vpn-host-sync").await.unwrap();
        assert!(retried);
        let runs = server
            .snapshot()
            .into_iter()
            .filter(|c| c.uri == "/rest/system/script/run")
            .count();
        assert_eq!(runs, 2);
    }

    #[test]
    fn digests_are_canonical() {
        let a = digest(Some(br#"{"number":"*1","name":"x"}"#));
        let b = digest(Some(br#"{ "name":"x", "number":"*1" }"#));
        assert_eq!(a, b);
        assert_eq!(a.len(), 12);
        assert_eq!(digest(None), "-");
        assert_ne!(digest(Some(b"[]")), digest(Some(b"[1]")));
    }
}
