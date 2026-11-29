//! A tiny HTTP/1.1 server for the unit tests.
//!
//! It answers one request per connection (`Connection: close`), records every
//! request and lets the test decide the answer - enough to exercise the REST
//! client and the modes without a real router.

use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;

#[derive(Clone, Debug)]
pub struct Call {
    pub method: String,
    pub uri: String,
    pub body: String,
    /// The `Authorization` header (empty when absent).
    pub authorization: String,
}

impl Call {
    pub fn is_write(&self) -> bool {
        self.method != "GET"
    }
}

/// A `Write` sink that can be read back after the run (the dry-run plan).
#[derive(Clone, Default)]
pub struct SharedBuf(pub std::sync::Arc<Mutex<Vec<u8>>>);

impl SharedBuf {
    pub fn text(&self) -> String {
        String::from_utf8_lossy(&self.0.lock().unwrap()).into_owned()
    }
}

impl std::io::Write for SharedBuf {
    fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
        self.0.lock().unwrap().extend_from_slice(buf);
        Ok(buf.len())
    }

    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

/// Writes `content` into a fresh temporary file and returns its path. Every call
/// gets its own directory, so the tests may run in parallel.
pub fn temp_file(name: &str, content: &str) -> String {
    static SEQ: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
    let dir = std::env::temp_dir().join(format!(
        "mikrotik-routing-{}-{}-{}",
        std::process::id(),
        SEQ.fetch_add(1, std::sync::atomic::Ordering::SeqCst),
        name
    ));
    std::fs::create_dir_all(&dir).unwrap();
    let path = dir.join(name);
    std::fs::write(&path, content).unwrap();
    path.to_string_lossy().into_owned()
}

pub type Responder = Arc<dyn Fn(&Call) -> (u16, String) + Send + Sync>;

pub struct FakeServer {
    /// `host:port` to put into MT_HOST.
    pub host: String,
    pub calls: Arc<Mutex<Vec<Call>>>,
}

impl FakeServer {
    pub async fn spawn(responder: Responder) -> FakeServer {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let host = listener.local_addr().unwrap().to_string();
        let calls = Arc::new(Mutex::new(Vec::new()));
        let seen = Arc::clone(&calls);
        tokio::spawn(async move {
            loop {
                let Ok((mut sock, _)) = listener.accept().await else {
                    break;
                };
                let responder = Arc::clone(&responder);
                let seen = Arc::clone(&seen);
                tokio::spawn(async move {
                    let Some(call) = read_request(&mut sock).await else {
                        return;
                    };
                    seen.lock().unwrap().push(call.clone());
                    let (status, body) = responder(&call);
                    let response = format!(
                        "HTTP/1.1 {status} {}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                        reason(status),
                        body.len()
                    );
                    let _ = sock.write_all(response.as_bytes()).await;
                    let _ = sock.shutdown().await;
                });
            }
        });
        FakeServer { host, calls }
    }

    pub fn snapshot(&self) -> Vec<Call> {
        self.calls.lock().unwrap().clone()
    }

    /// The requests that would change the router.
    pub fn writes(&self) -> Vec<Call> {
        self.snapshot()
            .into_iter()
            .filter(|c| c.is_write())
            .collect()
    }
}

fn reason(status: u16) -> &'static str {
    match status {
        200 => "OK",
        201 => "Created",
        204 => "No Content",
        400 => "Bad Request",
        404 => "Not Found",
        500 => "Internal Server Error",
        _ => "OK",
    }
}

async fn read_request(sock: &mut tokio::net::TcpStream) -> Option<Call> {
    let mut buf = Vec::new();
    let mut chunk = [0u8; 1024];
    loop {
        let n = sock.read(&mut chunk).await.ok()?;
        if n == 0 {
            return None;
        }
        buf.extend_from_slice(&chunk[..n]);
        if let Some(pos) = find(&buf, b"\r\n\r\n") {
            let head = String::from_utf8_lossy(&buf[..pos]).to_string();
            let mut lines = head.split("\r\n");
            let mut first = lines.next()?.split(' ');
            let method = first.next()?.to_string();
            let uri = first.next()?.to_string();
            let mut length = 0usize;
            let mut authorization = String::new();
            for line in lines {
                if let Some((name, value)) = line.split_once(':') {
                    if name.eq_ignore_ascii_case("content-length") {
                        length = value.trim().parse().unwrap_or(0);
                    }
                    if name.eq_ignore_ascii_case("authorization") {
                        authorization = value.trim().to_string();
                    }
                }
            }
            let body_start = pos + 4;
            while buf.len() < body_start + length {
                let n = sock.read(&mut chunk).await.ok()?;
                if n == 0 {
                    break;
                }
                buf.extend_from_slice(&chunk[..n]);
            }
            let body =
                String::from_utf8_lossy(&buf[body_start..(body_start + length).min(buf.len())])
                    .to_string();
            return Some(Call {
                method,
                uri,
                body,
                authorization,
            });
        }
    }
}

fn find(haystack: &[u8], needle: &[u8]) -> Option<usize> {
    haystack
        .windows(needle.len())
        .position(|window| window == needle)
}

/// A responder that answers the endpoints the report and the modes need with
/// minimal RouterOS-shaped JSON; everything else is a 404. The `?name=` lookup of
/// the script helpers is answered like a real router.
pub fn router_like() -> Responder {
    let routes: HashMap<&'static str, &'static str> = HashMap::from([
        (
            "/rest/routing/table",
            r#"[{".id":"*0","name":"main","fib":""},{".id":"*1","name":"vpn","fib":""}]"#,
        ),
        ("/rest/ip/route?routing-table=vpn", "[]"),
        ("/rest/ip/route?routing-table=main", "[]"),
        ("/rest/ip/firewall/mangle", "[]"),
        ("/rest/ip/firewall/raw", "[]"),
        ("/rest/ip/firewall/filter", "[]"),
        ("/rest/system/script", "[]"),
        ("/rest/system/scheduler", "[]"),
        ("/rest/file", "[]"),
        ("/rest/log", "[]"),
        (
            "/rest/system/resource",
            r#"{"board-name":"RB2011UiAS-2HnD","version":"7.24.2 (stable)","uptime":"2d19h27m12s"}"#,
        ),
    ]);
    Arc::new(move |call: &Call| {
        if call.uri.starts_with("/rest/system/script?name=") {
            let name = call.uri.trim_start_matches("/rest/system/script?name=");
            return (200, format!(r#"[{{".id":"*{name}"}}]"#));
        }
        if call.uri.starts_with("/rest/ip/firewall/address-list?list=") {
            return (200, "[]".to_string());
        }
        if let Some(body) = routes.get(call.uri.as_str()) {
            return (200, body.to_string());
        }
        (404, r#"{"error":404,"message":"Not Found"}"#.to_string())
    })
}
