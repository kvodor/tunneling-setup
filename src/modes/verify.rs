//! `--verify`: print the configured state and change nothing (bash:
//! `main_verify`). Only GET requests are sent: this mode is safe to run on the
//! live stand.

use crate::report::{self, Printer};

use super::{report_lists, Ctx, Error};

pub async fn verify(p: &mut Printer<'_>, ctx: &Ctx) -> Result<(), Error> {
    p.hdr("Environment")?;
    p.show_env(&ctx.cfg)?;

    let client = ctx.client();
    report::objects(p, &client, &ctx.cfg)
        .await
        .map_err(Error::Other)?;
    report::lists(p, &client, &report_lists(&ctx.cfg, &ctx.routes))
        .await
        .map_err(Error::Other)?;
    report::log_tail(p, &client, "vpn-")
        .await
        .map_err(Error::Other)
}
