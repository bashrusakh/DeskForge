use hbb_common::{bail, ResultType};
use std::{
    fs::File,
    path::{Path, PathBuf},
};

fn read_commands(path: &Path) -> ResultType<Vec<String>> {
    let file = File::open(path)?;
    Ok(serde_json::from_reader(file)?)
}

pub(crate) fn load_commands_from(path: Option<&Path>) -> ResultType<Option<Vec<String>>> {
    match path {
        Some(path) => read_commands(path).map(Some),
        None => Ok(None),
    }
}

// The bundled launcher supplies a freshly exported snapshot on every process
// start. Direct binary invocations without this setting keep their env defaults.
pub(crate) fn load_commands() -> ResultType<Option<Vec<String>>> {
    let path = std::env::var_os("DESKFORGE_NATIVE_STATE_FILE").map(PathBuf::from);
    load_commands_from(path.as_deref())
}

fn command_argument(option: &str) -> &str {
    option.split_once(' ').map_or(option, |(arg, _)| arg)
}

// Keep command syntax and argument validation aligned with the Go exporter.
pub(crate) fn validate_command(cmd: &str, option: &str) -> ResultType<()> {
    let arg = command_argument(option);
    if arg.is_empty() {
        bail!("native setting requires a nonempty argument");
    }
    match cmd {
        "always-use-relay" | "aur" | "must-login" | "ml" => {
            if !arg.eq_ignore_ascii_case("Y") && !arg.eq_ignore_ascii_case("N") {
                bail!("native policy must be Y or N");
            }
        }
        "downgrade-start-check" | "t" => {
            if !arg.bytes().all(|b| b.is_ascii_digit()) {
                bail!("invalid native delay");
            }
            let Ok(v) = arg.parse::<u64>() else {
                bail!("invalid native delay");
            };
            if v == 0
                || usize::try_from(v)
                    .ok()
                    .and_then(|v| v.checked_mul(1000))
                    .is_none()
            {
                bail!("invalid native delay");
            }
        }
        "downgrade-threshold"
        | "dt"
        | "limit-speed"
        | "ls"
        | "total-bandwidth"
        | "tb"
        | "single-bandwidth"
        | "sb" => {
            let Ok(v) = arg.parse::<f64>() else {
                bail!("invalid native limit");
            };
            if !v.is_finite() || v <= 0.0 {
                bail!("invalid native limit");
            }
        }
        _ => {}
    }
    Ok(())
}

fn split_command(command: &str) -> ResultType<(&str, &str)> {
    let trimmed = command.trim();
    let Some((cmd, option)) = trimmed.split_once(' ') else {
        bail!("native startup command requires an argument");
    };
    Ok((cmd, option))
}

fn validate_target_command<'a>(
    command: &'a str,
    allowed: &[&str],
    target_error: &str,
) -> ResultType<(&'a str, &'a str)> {
    let (cmd, option) = split_command(command)?;
    if !allowed.contains(&cmd) {
        bail!("{}", target_error);
    }
    validate_command(cmd, option)?;
    Ok((cmd, command_argument(option)))
}

pub(crate) fn validate_id_command(command: &str) -> ResultType<(&str, &str)> {
    validate_target_command(
        command,
        &[
            "relay-servers",
            "rs",
            "always-use-relay",
            "aur",
            "must-login",
            "ml",
        ],
        "invalid ID server startup policy",
    )
}

pub(crate) fn validate_relay_command(command: &str) -> ResultType<(&str, &str)> {
    validate_target_command(
        command,
        &[
            "blacklist-add",
            "ba",
            "blacklist-remove",
            "br",
            "blocklist-add",
            "Ba",
            "blocklist-remove",
            "Br",
            "downgrade-threshold",
            "dt",
            "downgrade-start-check",
            "t",
            "limit-speed",
            "ls",
            "total-bandwidth",
            "tb",
            "single-bandwidth",
            "sb",
        ],
        "invalid relay server startup policy",
    )
}

#[allow(dead_code)]
pub(crate) fn validate_id_commands<'a>(
    commands: &'a [String],
) -> ResultType<Vec<(&'a str, &'a str)>> {
    commands
        .iter()
        .map(|command| validate_id_command(command))
        .collect()
}

// Used by the hbbr binary; the shared library target compiles this module
// without a relay server, so the wrapper is dead there.
#[allow(dead_code)]
pub(crate) fn validate_relay_commands<'a>(
    commands: &'a [String],
) -> ResultType<Vec<(&'a str, &'a str)>> {
    commands
        .iter()
        .map(|command| validate_relay_command(command))
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;

    fn temp_file(name: &str) -> PathBuf {
        std::env::temp_dir().join(format!(
            "deskforge-startup-{}-{}-{}.json",
            std::process::id(),
            name,
            uuid::Uuid::new_v4()
        ))
    }

    #[test]
    fn load_command_snapshot_modes() {
        assert!(load_commands_from(None).unwrap().is_none());

        let missing = temp_file("missing");
        assert!(load_commands_from(Some(&missing)).is_err());

        let invalid = temp_file("invalid");
        fs::write(&invalid, "{invalid").unwrap();
        assert!(load_commands_from(Some(&invalid)).is_err());
        fs::remove_file(&invalid).unwrap();

        let empty = temp_file("empty");
        fs::write(&empty, "[]").unwrap();
        assert_eq!(load_commands_from(Some(&empty)).unwrap(), Some(Vec::new()));
        fs::remove_file(&empty).unwrap();

        let valid = temp_file("valid");
        fs::write(&valid, r#"["ml Y","blocklist-add 192.0.2.8"]"#).unwrap();
        assert_eq!(
            load_commands_from(Some(&valid)).unwrap(),
            Some(vec![
                "ml Y".to_owned(),
                "blocklist-add 192.0.2.8".to_owned()
            ])
        );
        fs::remove_file(&valid).unwrap();
    }

    #[test]
    fn validates_id_server_commands() {
        for command in [
            "ml Y",
            "must-login n",
            "aur y",
            "always-use-relay N",
            "rs 127.0.0.1:21117",
            "relay-servers 127.0.0.1:21117,127.0.0.1:21118",
        ] {
            assert!(validate_id_command(command).is_ok(), "rejected {command}");
        }
        for command in [
            "ml maybe",
            "ml",
            "ml ",
            "ml  Y",
            "aur X",
            "rs",
            "rs ",
            "relay-servers",
            "unknown Y",
        ] {
            assert!(validate_id_command(command).is_err(), "accepted {command}");
        }
    }

    #[test]
    fn validates_relay_server_commands() {
        for command in [
            "blocklist-add 192.0.2.8",
            "Ba 192.0.2.8",
            "blocklist-remove all",
            "Br 192.0.2.8",
            "blacklist-add 192.0.2.8",
            "ba 192.0.2.8",
            "blacklist-remove all",
            "br 192.0.2.8",
            "dt 0.5",
            "dt .5",
            "downgrade-threshold 1e3",
            "t 1",
            "t 01",
            "downgrade-start-check 1800",
            "ls 10",
            "ls 1E+2",
            "limit-speed 10.5",
            "tb 128",
            "total-bandwidth 0.25",
            "sb 32",
            "single-bandwidth 32",
            "t 18446744073709551",
        ] {
            assert!(
                validate_relay_command(command).is_ok(),
                "rejected {command}"
            );
        }
        for command in [
            "Ba",
            "blocklist-add",
            "Br ",
            "br",
            "ml maybe",
            "dt 0",
            "dt -1",
            "downgrade-threshold NaN",
            "ls inf",
            "limit-speed -inf",
            "sb 0",
            "tb NaN",
            "tb 1_0",
            "tb 0x1p2",
            "total-bandwidth 0",
            "dt 1_0",
            "ls 0X1P2",
            "t 0",
            "t -1",
            "t 1.5",
            "t 1_0",
            "t 0x10",
            "t +1",
            "t 18446744073709552",
            "t 18446744073709551616",
        ] {
            assert!(
                validate_relay_command(command).is_err(),
                "accepted {command}"
            );
        }
    }
}
