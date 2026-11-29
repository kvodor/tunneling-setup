//! `--setup`: configure the router from scratch (bash: `main_setup`) - preflight,
//! upload the scripts, apply `vpn-setup`, then refresh the IP lists.

use crate::config;
use crate::report::Printer;
use crate::ros::Client;

use super::{start, update, upload, Ctx, Error};

/// Configures the router: preflight, upload the five scripts, apply `vpn-setup`,
/// then refresh the IP lists.
///
/// This is the destructive mode: `vpn-setup` clears the managed address lists and
/// recreates every object it owns. Take a backup (`/export`) before running it on a
/// live stand.
pub async fn setup(p: &mut Printer<'_>, ctx: &Ctx) -> Result<(), Error> {
    let client = ctx.client();
    preflight(p, &client, ctx).await?;

    p.hdr("Push RouterOS scripts")?;
    for name in [
        config::UPDATE_SCRIPT,
        config::APPLY_SCRIPT,
        config::DST_SCRIPT,
        config::SYNC_SCRIPT,
        config::SETUP_SCRIPT,
    ] {
        upload(p, &client, name, &ctx.cfg, &ctx.routes).await?;
    }

    p.hdr(&format!("Apply configuration ({})", config::SETUP_SCRIPT))?;
    if start(p, &client, config::SETUP_SCRIPT).await.is_err() {
        p.err("configuration NOT applied - see the error above")?;
        return Err(Error::Failed);
    }
    p.line(&format!("   {} finished", config::SETUP_SCRIPT))?;

    update::update(p, ctx).await
}

/// Prints the environment, checks the REST API and pings the tunnel gateway
/// (bash: `preflight`). A dead REST API stops the setup, a silent gateway only
/// produces a warning.
async fn preflight(p: &mut Printer<'_>, client: &Client, ctx: &Ctx) -> Result<(), Error> {
    p.hdr("Preflight")?;
    p.show_env(&ctx.cfg)?;

    match client.system_resource().await {
        Err(_) => {
            p.err(&format!(
                "cannot talk to the RouterOS REST API at {} - check MT_HOST/MT_USER/MT_PASS in {}",
                ctx.cfg.rest(),
                ctx.cfg.path
            ))?;
            return Err(Error::Failed);
        }
        Ok(res) => p.line(&format!(
            "   router: {} | RouterOS {} | uptime {}",
            res.board_name, res.version, res.uptime
        ))?,
    }

    let (reachable, available) = crate::ping::gateway(&ctx.cfg.tunnel_gw).await;
    if available {
        if reachable {
            p.line(&format!(
                "   tunnel gateway {} reachable",
                ctx.cfg.tunnel_gw
            ))?;
        } else {
            p.warn(&format!(
                "tunnel gateway {} does not answer ping (continuing)",
                ctx.cfg.tunnel_gw
            ))?;
        }
    }
    Ok(())
}

/// Prints the state of the router (bash: `show_objects`, called from the `--setup`
/// branch right after `main_setup`).
pub async fn objects(p: &mut Printer<'_>, client: &Client, ctx: &Ctx) -> Result<(), Error> {
    crate::report::objects(p, client, &ctx.cfg)
        .await
        .map_err(Error::Other)
}
