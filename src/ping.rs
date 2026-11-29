//! Gateway reachability: the preflight only warns when the RaspberryPi does not
//! answer, so a missing `ping` binary is not an error either.

use std::process::Stdio;

use tokio::process::Command;

/// Reports whether the tunnel gateway answers. The second result is false when the
/// host has no ping at all (bash: `command -v ping`) and the check is skipped.
/// The flags are platform specific: POSIX `-c/-W`, Windows `-n/-w`.
pub async fn gateway(gw: &str) -> (bool, bool) {
    let candidates: [(&str, &[&str]); 2] = if cfg!(windows) {
        [
            ("ping.exe", &["-n", "1", "-w", "2000"]),
            ("ping", &["-n", "1", "-w", "2000"]),
        ]
    } else {
        [("ping", &["-c1", "-W2"]), ("ping", &["-c1", "-W2"])]
    };

    for (program, flags) in candidates {
        match Command::new(program)
            .args(flags)
            .arg(gw)
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .status()
            .await
        {
            Ok(status) => return (status.success(), true),
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => continue,
            Err(_) => return (false, true),
        }
    }
    (false, false)
}
