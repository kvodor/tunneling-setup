//! `--update`: refresh the IP lists on the router (bash: `main_update`).
//!
//! The refresh runs in stages on purpose: the router kills a script started
//! through the REST API after 60 seconds (`Session closed`), so "collect into the
//! staging list", "rebuild the service lists", "rebuild the union list" and "top
//! up the wildcard names" are four separate REST calls. Each script is
//! re-uploaded right before it is started, exactly like bash does.

use std::time::Instant;

use crate::config;
use crate::report::{self, Printer};

use super::{elapsed, report_lists, start, upload, Ctx, Error};

pub async fn update(p: &mut Printer<'_>, ctx: &Ctx) -> Result<(), Error> {
    let client = ctx.client();
    p.hdr(&format!("Refresh IP lists ({})", config::UPDATE_SCRIPT))?;

    let t0 = Instant::now();
    upload(p, &client, config::UPDATE_SCRIPT, &ctx.cfg, &ctx.routes).await?;
    if start(p, &client, config::UPDATE_SCRIPT).await.is_err() {
        p.err("IP lists NOT staged - see the error above")?;
        p.warn("if this followed --setup the lists are empty now - run --update again")?;
        return Err(Error::Failed);
    }
    p.line(&format!(
        "   stage 1/3 {} finished in {}s",
        config::UPDATE_SCRIPT,
        elapsed(t0)
    ))?;

    let t1 = Instant::now();
    upload(p, &client, config::APPLY_SCRIPT, &ctx.cfg, &ctx.routes).await?;
    if start(p, &client, config::APPLY_SCRIPT).await.is_err() {
        p.err("staged IP lists NOT applied - see the error above")?;
        return Err(Error::Failed);
    }
    p.line(&format!(
        "   stage 2/3 {} finished in {}s",
        config::APPLY_SCRIPT,
        elapsed(t1)
    ))?;

    let t2 = Instant::now();
    upload(p, &client, config::DST_SCRIPT, &ctx.cfg, &ctx.routes).await?;
    if start(p, &client, config::DST_SCRIPT).await.is_err() {
        p.err(&format!(
            "union list {} NOT rebuilt - see the error above",
            ctx.cfg.dst_list
        ))?;
        return Err(Error::Failed);
    }
    p.line(&format!(
        "   stage 3/3 {} finished in {}s",
        config::DST_SCRIPT,
        elapsed(t2)
    ))?;

    // The wildcard top-up is best effort: the lists themselves are up to date at
    // this point, so a failure only produces a warning - and the exit code stays 0,
    // exactly like in bash.
    let t3 = Instant::now();
    upload(p, &client, config::SYNC_SCRIPT, &ctx.cfg, &ctx.routes).await?;
    if start(p, &client, config::SYNC_SCRIPT).await.is_err() {
        p.warn("wildcard hostnames NOT synced (the IP lists themselves are up to date)")?;
    } else {
        p.line(&format!(
            "   {} finished in {}s",
            config::SYNC_SCRIPT,
            elapsed(t3)
        ))?;
    }

    report::lists(p, &client, &report_lists(&ctx.cfg, &ctx.routes))
        .await
        .map_err(Error::Other)?;
    report::log_tail(p, &client, "vpn-")
        .await
        .map_err(Error::Other)
}
