//! Command `mikrotik-routing`: configure MikroTik routing through the
//! RaspberryPi -> VPS OpenConnect tunnel. The tool pushes the RouterOS scripts,
//! runs them over the REST API and verifies the result. `--dry-run` prints the
//! requests a mode would send instead of applying them.
//!
//! The RouterOS scripts are the templates from `assets/rsc/*.rsc`, embedded into
//! the binary; the output and the exit codes are stable.

mod config;
mod modes;
mod net;
mod ping;
mod report;
mod ros;
mod routing;
mod rsc;
mod sha256;

mod console;

#[cfg(test)]
mod test_server;

use std::io::{self, Write};

use report::Printer;

// Exit codes, same as the bash script.
const EXIT_OK: u8 = 0;
const EXIT_FAILED: u8 = 1; // configuration/update failed
const EXIT_USAGE: u8 = 2; // credentials missing or unknown option

#[tokio::main]
async fn main() {
    console::enable_ansi();
    let mut stdout = io::stdout();
    let mut stderr = io::stderr();
    let code = run(std::env::args().skip(1).collect(), &mut stdout, &mut stderr).await;
    std::process::exit(i32::from(code));
}

/// The dispatcher (the `case` of the bash script); returns the exit code.
/// Branches are handled in the same order as in bash: help first, then the
/// unknown-option branch, then `.env`, then the credentials check.
pub async fn run(args: Vec<String>, stdout: &mut dyn Write, stderr: &mut dyn Write) -> u8 {
    run_with(args, stdout, stderr, None, None).await
}

/// `run` with the dry-run sink and the env-file path injectable: the tests point
/// both at temporary files.
pub async fn run_with(
    args: Vec<String>,
    stdout: &mut dyn Write,
    stderr: &mut dyn Write,
    plan_sink: Option<Box<dyn Write + Send>>,
    env_file: Option<String>,
) -> u8 {
    let (dry_run, config_flag, rest) = match split_args(&args) {
        Ok(v) => v,
        Err(err) => {
            let mut p = Printer::new(stdout);
            let _ = p.err(&err);
            let _ = p.raw(USAGE);
            return EXIT_USAGE;
        }
    };

    let arg = rest
        .first()
        .cloned()
        .unwrap_or_else(|| "--setup".to_string());
    if arg == "-h" || arg == "--help" || arg == "help" {
        let _ = stdout.write_all(USAGE.as_bytes());
        return EXIT_OK;
    }

    {
        let mut p = Printer::new(&mut *stdout);
        let known = matches!(
            arg.as_str(),
            "--setup"
                | "--all"
                | "--update"
                | "--update-only"
                | "--verify"
                | "--test"
                | "--cleanup"
                | "--print-rsc"
                | "--print-config"
        );
        if !known {
            let _ = p.err(&format!("unknown option: {arg}"));
            let _ = p.raw(USAGE);
            return EXIT_USAGE;
        }
    }

    // --print-config: only the configuration, without .env and without the router
    if arg == "--print-config" {
        return print_config(stdout, stderr, &config_flag);
    }

    // Routed resources (lists, sources, hosts, wildcards, acceptance checks) live
    // only in routing.yml; every mode needs them.
    let route_path = match routing::resolve_path(&config_flag) {
        Ok(path) => path,
        Err(err) => {
            let _ = writeln!(stderr, "mikrotik-routing: {err}");
            return EXIT_FAILED;
        }
    };
    let routes = match routing::load(&route_path) {
        Ok(routes) => routes,
        Err(err) => {
            let _ = writeln!(stderr, "mikrotik-routing: {err}");
            return EXIT_FAILED;
        }
    };

    let env_path = match env_file.map(Ok).unwrap_or_else(config::resolve_path) {
        Ok(path) => path,
        Err(err) => {
            let _ = writeln!(stderr, "mikrotik-routing: {err}");
            return EXIT_FAILED;
        }
    };
    let cfg = match config::load(&env_path) {
        Ok(cfg) => cfg,
        Err(err) => {
            let _ = writeln!(stderr, "mikrotik-routing: cannot read {env_path}: {err}");
            return EXIT_FAILED;
        }
    };

    // bash: require_credentials before every mode that talks to the router;
    // --print-rsc needs no credentials (it only renders the embedded texts)
    if arg != "--print-rsc" {
        if let Err(err) = cfg.require_credentials() {
            let mut p = Printer::new(stdout);
            let _ = p.err(&err);
            return EXIT_USAGE;
        }
    }

    let plan = if dry_run {
        Some(ros::Planner::new(
            plan_sink.unwrap_or_else(|| Box::new(io::stdout())),
        ))
    } else {
        None
    };
    let ctx = modes::Ctx {
        cfg,
        routes,
        plan: plan.clone(),
    };

    // In a dry run the plan goes to stdout (one request per line) and the mode's
    // commentary to stderr, so the plan stays clean and comparable.
    let mut mode_err: Option<String> = None;
    let code = {
        let out: &mut dyn Write = if dry_run { &mut *stderr } else { &mut *stdout };
        let mut p = Printer::new(out);
        dispatch(&mut p, &arg, &ctx, &mut mode_err).await
    };
    if let Some(err) = mode_err {
        let _ = writeln!(stderr, "mikrotik-routing: {err}");
    }
    if dry_run {
        let planned = ctx.plan.as_ref().map(|p| p.count()).unwrap_or(0);
        let _ = writeln!(
            stderr,
            "mikrotik-routing: dry run - {planned} request(s) planned, nothing was sent"
        );
    }
    code
}

/// Executes the selected mode (the second half of the bash `case` statement).
async fn dispatch(
    p: &mut Printer<'_>,
    arg: &str,
    ctx: &modes::Ctx,
    mode_err: &mut Option<String>,
) -> u8 {
    use modes::Error;

    let outcome: Result<u8, Error> = match arg {
        "--print-rsc" => modes::printrsc::print_rsc(p, ctx).map(|_| EXIT_OK),
        "--verify" => modes::verify::verify(p, ctx).await.map(|_| EXIT_OK),
        "--update" | "--update-only" => modes::update::update(p, ctx).await.map(|_| EXIT_OK),
        "--cleanup" => modes::cleanup::cleanup(p, ctx).await.map(|_| EXIT_OK),
        "--test" => modes::test::test(p, ctx).await.map(|fails| fails as u8),
        _ => match modes::setup::setup(p, ctx).await {
            Err(err) => Err(err),
            Ok(()) => {
                // bash: main_setup || exit 1; show_objects; main_test
                let client = ctx.client();
                match modes::setup::objects(p, &client, ctx).await {
                    Err(err) => Err(err),
                    Ok(()) => modes::test::test(p, ctx).await.map(|fails| fails as u8),
                }
            }
        },
    };

    match outcome {
        Ok(code) => code,
        Err(Error::Failed) => EXIT_FAILED,
        Err(Error::Other(err)) => {
            *mode_err = Some(err);
            EXIT_FAILED
        }
    }
}

/// Pulls the modifiers out of the argument list: `--dry-run` (combines with any
/// mode) and `--config PATH` (the routing configuration file). The remaining
/// arguments are the mode. Both forms `--setup --dry-run` and `--dry-run --setup`
/// mean the same.
fn split_args(args: &[String]) -> Result<(bool, String, Vec<String>), String> {
    let mut dry_run = false;
    let mut config = String::new();
    let mut rest = Vec::new();
    let mut i = 0;
    while i < args.len() {
        let a = &args[i];
        if a == "--dry-run" {
            dry_run = true;
        } else if a == "--config" {
            let Some(value) = args.get(i + 1) else {
                return Err("--config needs a file path".to_string());
            };
            config = value.clone();
            i += 1;
        } else if let Some(value) = a.strip_prefix("--config=") {
            config = value.to_string();
        } else {
            rest.push(a.clone());
        }
        i += 1;
    }
    Ok((dry_run, config, rest))
}

/// Prints the effective routing configuration as YAML. It needs no credentials and
/// never touches the router, so it is safe to run anywhere.
fn print_config(stdout: &mut dyn Write, stderr: &mut dyn Write, explicit: &str) -> u8 {
    let path = match routing::resolve_path(explicit) {
        Ok(path) => path,
        Err(err) => {
            let _ = writeln!(stderr, "mikrotik-routing: {err}");
            return EXIT_FAILED;
        }
    };
    let cfg = match routing::load(&path) {
        Ok(cfg) => cfg,
        Err(err) => {
            let _ = writeln!(stderr, "mikrotik-routing: {err}");
            return EXIT_USAGE;
        }
    };
    let data = match serde_yaml::to_string(&cfg) {
        Ok(text) => text,
        Err(err) => {
            let _ = writeln!(stderr, "mikrotik-routing: {err}");
            return EXIT_FAILED;
        }
    };
    let _ = writeln!(stdout, "# {path}");
    if stdout.write_all(data.as_bytes()).is_err() {
        return EXIT_FAILED;
    }
    EXIT_OK
}

#[cfg(test)]
// `const USAGE` follows the tests module in this file; the tests are grouped next
// to the dispatcher they exercise.
#[allow(clippy::items_after_test_module)]
mod tests {
    use super::*;
    use crate::test_server::{router_like, temp_file, FakeServer, SharedBuf};
    use std::sync::Arc;

    fn routing_path() -> String {
        concat!(env!("CARGO_MANIFEST_DIR"), "/routing.yml").to_string()
    }

    fn env_file(host: &str) -> String {
        temp_file(
            "cli.env",
            &format!("MT_HOST={host}\nMT_USER=admin\nMT_PASS=admin\n"),
        )
    }

    struct Output {
        code: u8,
        stdout: String,
        stderr: String,
        plan: String,
    }

    async fn run_args(args: &[&str], env: &str) -> Output {
        let plan = SharedBuf::default();
        let mut stdout: Vec<u8> = Vec::new();
        let mut stderr: Vec<u8> = Vec::new();
        let code = run_with(
            args.iter().map(|s| s.to_string()).collect(),
            &mut stdout,
            &mut stderr,
            Some(Box::new(plan.clone())),
            Some(env.to_string()),
        )
        .await;
        Output {
            code,
            stdout: String::from_utf8_lossy(&stdout).into_owned(),
            stderr: String::from_utf8_lossy(&stderr).into_owned(),
            plan: plan.text(),
        }
    }

    #[tokio::test]
    async fn unknown_option_prints_usage_and_exits_2() {
        let out = run_args(&["--bogus"], &env_file("127.0.0.1:1")).await;
        assert_eq!(out.code, EXIT_USAGE);
        assert!(
            out.stdout.contains("unknown option: --bogus"),
            "{}",
            out.stdout
        );
        assert!(out.stdout.contains("\x1b[31m"), "the error is red");
        assert!(out.stdout.contains("Usage"));
    }

    #[tokio::test]
    async fn help_exits_0() {
        for flag in ["-h", "--help", "help"] {
            let out = run_args(&[flag], &env_file("127.0.0.1:1")).await;
            assert_eq!(out.code, EXIT_OK);
            assert!(out.stdout.starts_with("Usage"), "{}", out.stdout);
        }
    }

    #[tokio::test]
    async fn print_rsc_needs_no_credentials_and_no_network() {
        let server = FakeServer::spawn(Arc::new(|_: &crate::test_server::Call| {
            (500, "unexpected request".to_string())
        }))
        .await;
        let env = temp_file("no-creds.env", &format!("MT_HOST={}\n", server.host));
        let out = run_args(&["--print-rsc", "--config", &routing_path()], &env).await;
        assert_eq!(out.code, EXIT_OK);
        for name in [
            "vpn-setup",
            "vpn-ips-update",
            "vpn-ips-apply",
            "vpn-dst-build",
            "vpn-host-sync",
        ] {
            assert!(
                out.stdout
                    .contains(&format!("########## {name} (RouterOS) ##########")),
                "missing header for {name}"
            );
        }
        assert!(
            server.snapshot().is_empty(),
            "--print-rsc queried the router"
        );
    }

    #[tokio::test]
    async fn verify_is_read_only() {
        let server = FakeServer::spawn(router_like()).await;
        let out = run_args(
            &["--verify", "--config", &routing_path()],
            &env_file(&server.host),
        )
        .await;
        assert_eq!(out.code, EXIT_OK, "stderr: {}", out.stderr);
        for want in [
            "== Environment ==",
            "== Routing ==",
            "== Address lists ==",
            "== Router log (vpn-*) ==",
            "    vpn fib=",
        ] {
            assert!(out.stdout.contains(want), "missing {want}: {}", out.stdout);
        }
        assert!(
            server.writes().is_empty(),
            "verify wrote: {:?}",
            server.writes()
        );
    }

    #[tokio::test]
    async fn update_dry_run_plans_eight_requests() {
        let server = FakeServer::spawn(router_like()).await;
        let out = run_args(
            &["--update", "--dry-run", "--config", &routing_path()],
            &env_file(&server.host),
        )
        .await;
        assert_eq!(out.code, EXIT_OK, "stderr: {}", out.stderr);
        assert!(server.writes().is_empty(), "dry run wrote");

        let lines: Vec<&str> = out.plan.lines().collect();
        assert_eq!(lines.len(), 8, "plan: {}", out.plan);
        for line in lines {
            assert!(
                line.starts_with("PATCH ") || line.starts_with("POST "),
                "unexpected plan line {line:?}"
            );
            assert!(
                line.contains(" digest="),
                "plan line without digest: {line:?}"
            );
        }
        assert!(
            out.stderr
                .contains("dry run - 8 request(s) planned, nothing was sent"),
            "stderr: {}",
            out.stderr
        );
    }

    #[tokio::test]
    async fn cleanup_and_setup_dry_runs_plan_the_same_requests() {
        let server = FakeServer::spawn(router_like()).await;
        let env = env_file(&server.host);

        let cleanup = run_args(
            &["--cleanup", "--dry-run", "--config", &routing_path()],
            &env,
        )
        .await;
        assert_eq!(cleanup.code, EXIT_OK, "stderr: {}", cleanup.stderr);
        assert_eq!(cleanup.plan.lines().count(), 8, "{}", cleanup.plan);

        // The full --setup dispatcher would also run the acceptance checks (real
        // HTTPS requests), so the plan is asserted through the mode itself.
        let cfg = config::load(&env).unwrap();
        let routes = routing::load(&routing_path()).unwrap();
        let plan = SharedBuf::default();
        let ctx = modes::Ctx {
            cfg,
            routes,
            plan: Some(ros::Planner::new(Box::new(plan.clone()))),
        };
        let mut out: Vec<u8> = Vec::new();
        {
            let mut p = Printer::new(&mut out);
            modes::setup::setup(&mut p, &ctx).await.unwrap();
        }
        assert_eq!(plan.text().lines().count(), 14, "{}", plan.text());
        assert!(server.writes().is_empty());
    }

    #[tokio::test]
    async fn missing_routing_config_hints_at_the_example() {
        let missing = temp_file("absent.yml", "");
        std::fs::remove_file(&missing).ok();
        let out = run_args(
            &["--verify", "--config", &missing],
            &env_file("127.0.0.1:1"),
        )
        .await;
        assert_eq!(out.code, EXIT_FAILED);
        assert!(
            out.stderr.contains("routing.example.yml"),
            "stderr: {}",
            out.stderr
        );
    }

    #[tokio::test]
    async fn print_config_needs_no_environment() {
        let absent_env = temp_file("absent.env", "");
        std::fs::remove_file(&absent_env).ok();
        let out = run_args(
            &["--print-config", "--config", &routing_path()],
            &absent_env,
        )
        .await;
        assert_eq!(out.code, EXIT_OK, "stderr: {}", out.stderr);
        for want in ["# ", "version: 1", "list: vpn-extra", "wildcards:"] {
            assert!(out.stdout.contains(want), "missing {want}: {}", out.stdout);
        }
    }

    #[tokio::test]
    async fn credentials_are_required() {
        let env = temp_file("empty-creds.env", "MT_HOST=127.0.0.1\nMT_USER=\nMT_PASS=\n");
        let out = run_args(&["--verify", "--config", &routing_path()], &env).await;
        assert_eq!(out.code, EXIT_USAGE);
        assert!(
            out.stdout.contains("RouterOS credentials are not set"),
            "{}",
            out.stdout
        );
        assert!(out.stdout.contains(&env), "the env path is named");
    }

    #[tokio::test]
    async fn an_unreachable_router_is_reported_on_stderr() {
        let out = run_args(
            &["--update", "--config", &routing_path()],
            &env_file("127.0.0.1:1"),
        )
        .await;
        assert_eq!(out.code, EXIT_FAILED);
        assert!(
            out.stderr.contains("mikrotik-routing: GET /system/script"),
            "stderr: {}",
            out.stderr
        );
    }
}

const USAGE: &str = r#"Usage
  mikrotik-routing              # full setup + immediate IP refresh + tests
  mikrotik-routing --update     # only refresh IP lists now
  mikrotik-routing --verify     # print configured state
  mikrotik-routing --test       # acceptance tests (https from this host)
  mikrotik-routing --cleanup    # remove everything this tool created
  mikrotik-routing --print-rsc  # print the embedded RouterOS scripts
  mikrotik-routing --print-config # print the effective routing configuration
  mikrotik-routing --dry-run    # print the REST calls a mode would send

  --dry-run can be combined with any mode: --setup --dry-run, --update --dry-run,
  --cleanup --dry-run.
  --config PATH selects another routing.yml (default: next to the binary, or
  the CONFIG_FILE variable).

Credentials
  The routing itself is configured in routing.yml (no secrets there). The RouterOS
  login (MT_USER/MT_PASS) is read from .env next to the binary - copy .env.example
  to .env and fill it in; there are no built-in login/password defaults, and without
  them the modes that talk to the router exit with code 2. ENV_FILE=<path> selects
  another file; values are also taken from the environment and the file overrides
  them. The RPI_*/VPS_* entries of .env are reference only (not used here).

Notes
  * Build: Rust 1.80+ with Tokio (cargo build --release). The RouterOS texts are
    embedded, so at runtime no curl and no python3 are needed.
  * The RouterOS scripts live in assets/rsc/*.rsc, are embedded into the binary
    and are pushed with the routed resources of routing.yml (lists, sources,
    hostnames, wildcard zones, acceptance checks) and the parameters of .env
    substituted. Add a resource to routing.yml - no rebuild is needed.
  * Exit codes: 0 - ok, 1 - failed, 2 - credentials/usage, --test - number of
    failed checks.

"#;
