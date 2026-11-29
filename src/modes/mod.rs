//! The modes: `--setup`, `--update`, `--verify`, `--test`, `--cleanup`,
//! `--print-rsc`. Each takes a [`Ctx`] (configuration, routed resources and the
//! optional dry-run planner) and writes its report through a
//! [`Printer`](crate::report::Printer).

pub mod cleanup;
pub mod printrsc;
pub mod setup;
pub mod test;
pub mod update;
pub mod verify;

use std::fmt;
use std::sync::Arc;
use std::time::Instant;

use crate::config::Config;
use crate::report::Printer;
use crate::ros::{Client, Planner};
use crate::routing::{self, Routing};
use crate::rsc;

/// A mode failed after printing the reason itself; the caller exits with code 1
/// without adding another message (this keeps the output identical to the bash
/// version, which prints the reason inside the mode).
#[derive(Debug)]
pub struct Failed;

/// Everything a mode needs besides the output stream.
#[derive(Clone)]
pub struct Ctx {
    pub cfg: Config,
    pub routes: Routing,
    /// `Some` in a dry run: state-changing requests are planned, not sent.
    pub plan: Option<Arc<Planner>>,
}

impl Ctx {
    /// A RouterOS client for this context (planner included).
    pub fn client(&self) -> Client {
        Client::new(&self.cfg, self.plan.clone())
    }
}

/// The error type of a mode: `Failed` means "the reason is already printed".
#[derive(Debug)]
pub enum Error {
    Failed,
    Other(String),
}

impl fmt::Display for Error {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Error::Failed => write!(f, "mode failed"),
            Error::Other(msg) => write!(f, "{msg}"),
        }
    }
}

impl std::error::Error for Error {}

impl From<String> for Error {
    fn from(msg: String) -> Self {
        Error::Other(msg)
    }
}

impl From<std::io::Error> for Error {
    fn from(err: std::io::Error) -> Self {
        Error::Other(err.to_string())
    }
}

impl From<Failed> for Error {
    fn from(_: Failed) -> Self {
        Error::Failed
    }
}

/// Renders the embedded script with the values in effect and pushes it to the
/// router, printing the bash line for the result.
pub async fn upload(
    p: &mut Printer<'_>,
    client: &Client,
    name: &str,
    cfg: &Config,
    routes: &Routing,
) -> Result<(), Error> {
    let text = rsc::render(name, cfg, routes)?;
    let created = client.push_script(name, &text).await?;
    if created {
        p.line(&format!("  RouterOS script '{name}' created"))?;
    } else {
        p.line(&format!("  RouterOS script '{name}' updated"))?;
    }
    Ok(())
}

/// Starts a script and prints what bash prints: the retry warning, and the failure
/// with the body of the answer.
pub async fn start(p: &mut Printer<'_>, client: &Client, name: &str) -> Result<(), Error> {
    match client.run_script(name).await {
        Ok(retried) => {
            if retried {
                p.warn(&format!(
                    "RouterOS script '{name}': first start failed, retry succeeded"
                ))?;
            }
            Ok(())
        }
        Err(err) => {
            p.err(&err)?;
            Err(Error::Failed)
        }
    }
}

/// Whole seconds, like bash's `$SECONDS` arithmetic.
pub fn elapsed(since: Instant) -> u64 {
    since.elapsed().as_secs()
}

/// The list names `--verify` and `--update` print: the union list, the service
/// lists from `routing.yml`, the staging list and the legacy names.
pub fn report_lists(cfg: &Config, routes: &Routing) -> Vec<String> {
    let mut names = vec![cfg.dst_list.clone()];
    names.extend(routes.service_lists());
    names.push(cfg.stage_list.clone());
    names.extend(routing::LEGACY_LISTS.iter().map(|s| s.to_string()));
    names
}
