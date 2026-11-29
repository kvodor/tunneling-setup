//! `--cleanup`: remove everything `--setup` creates (bash: `main_cleanup`).
//!
//! The removal itself runs in the `vpn-cleanup` script on the router, which is
//! pushed and started first. The scripts are deleted one by one afterwards - a
//! script cannot remove itself while it is still running.

use crate::config;
use crate::report::{self, Printer};

use super::{start, upload, Ctx, Error};

pub async fn cleanup(p: &mut Printer<'_>, ctx: &Ctx) -> Result<(), Error> {
    let client = ctx.client();

    p.hdr("Cleanup")?;

    upload(p, &client, config::CLEANUP_SCRIPT, &ctx.cfg, &ctx.routes).await?;
    // bash runs the script without checking the result and goes on with the
    // deletion; the failure line has already been printed by start()
    let _ = start(p, &client, config::CLEANUP_SCRIPT).await;

    p.line("   router objects removed")?;

    for name in [
        config::UPDATE_SCRIPT,
        config::APPLY_SCRIPT,
        config::DST_SCRIPT,
        config::SYNC_SCRIPT,
        config::SETUP_SCRIPT,
        config::CLEANUP_SCRIPT,
    ] {
        let id = client.script_id(name).await?;
        if id.is_empty() {
            continue; // bash: [ -n "$id" ] && ...
        }
        client.delete(&format!("/system/script/{id}")).await?;
        p.line(&format!("   RouterOS script '{name}' deleted"))?;
    }

    report::objects(p, &client, &ctx.cfg)
        .await
        .map_err(Error::Other)
}
