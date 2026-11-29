//! `--print-rsc`: print the embedded RouterOS scripts parameterised with the
//! values in effect. No credentials and no network are needed: the texts come from
//! the binary itself.

use crate::report::Printer;
use crate::rsc;

use super::{Ctx, Error};

/// Headers and the blank lines between the blocks are stable, so the output can be
/// diffed between runs.
pub fn print_rsc(p: &mut Printer<'_>, ctx: &Ctx) -> Result<(), Error> {
    for (i, name) in rsc::NAMES.iter().enumerate() {
        let text = rsc::render(name, &ctx.cfg, &ctx.routes)?;
        p.line(&format!("########## {name} (RouterOS) ##########"))?;
        p.raw(&text)?;
        if i < rsc::NAMES.len() - 1 {
            p.line("")?;
        }
    }
    Ok(())
}
