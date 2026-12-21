use clap::{Arg, Command};
pub mod command_line;
mod common;
mod metrics;
mod relay_server;
mod startup;
use flexi_logger::*;
use hbb_common::{config::RELAY_PORT, ResultType};
use relay_server::*;
mod version {
    include!(concat!(env!("OUT_DIR"), "/version.rs"));
}

fn main() -> ResultType<()> {
    let _logger = Logger::try_with_env_or_str("info")?
        .log_to_stdout()
        .format(opt_format)
        .write_mode(WriteMode::Async)
        .start()?;
    let matches = command().get_matches();
    if let Ok(v) = ini::Ini::load_from_file(".env") {
        if let Some(section) = v.section(None::<String>) {
            section.iter().for_each(|(k, v)| std::env::set_var(k, v));
        }
    }
    // The ID server maps CLI arguments to the environment in init_args; share
    // that mapping so a CLI value replaces every `.env` spelling of the option.
    for (name, value) in common::cli_env_overrides(&matches) {
        std::env::set_var(name, value);
    }
    let mut port = RELAY_PORT;
    if let Ok(v) = std::env::var("PORT") {
        let v: i32 = v.parse().unwrap_or_default();
        if v > 0 {
            port = v + 1;
        }
    }
    start(
        matches
            .get_one::<String>("port")
            .map(String::as_str)
            .unwrap_or(&port.to_string()),
        matches
            .get_one::<String>("key")
            .map(String::as_str)
            .unwrap_or(&std::env::var("KEY").unwrap_or_default()),
    )?;
    Ok(())
}

fn command() -> Command {
    Command::new("hbbr")
        .version(version::VERSION)
        .author("Purslane Ltd. <info@rustdesk.com>")
        .about("RustDesk Relay Server")
        .arg(
            Arg::new("port")
                .short('p')
                .long("port")
                .value_name("NUMBER")
                .help("Sets the listening port (default: 21117)"),
        )
        .arg(
            Arg::new("key")
                .short('k')
                .long("key")
                .value_name("KEY")
                .help("Only allow the client with the same key"),
        )
        .arg(
            Arg::new("hbbr-metrics-port")
                .long("metrics-port")
                .value_name("NUMBER")
                .help("Sets the Prometheus metrics and health endpoint port (default: disabled)"),
        )
        .arg(
            Arg::new("metrics-addr")
                .long("metrics-addr")
                .value_name("IP")
                .help("Sets the metrics listen address (default: 0.0.0.0 when enabled)"),
        )
        .arg(
            Arg::new("trusted-proxies")
                .long("trusted-proxies")
                .value_name("LIST")
                .help("Trust X-Real-IP/X-Forwarded-For only from these proxy IPs or CIDRs, separated by comma (default: none)"),
        )
        .arg(
            Arg::new("ws-socket")
                .long("ws-socket")
                .value_name("PATH")
                .help("Serves the WebSocket endpoint on a unix socket instead of TCP"),
        )
        .arg(
            Arg::new("ws-only")
                .long("ws-only")
                .value_name("Y|N")
                .help("Opens only the WebSocket endpoint, without the native relay listener"),
        )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn cli_preserves_existing_options() {
        let matches = command()
            .try_get_matches_from([
                "hbbr",
                "-p",
                "21127",
                "--key=-",
                "--metrics-port",
                "9100",
                "--metrics-addr",
                "127.0.0.1",
                "--trusted-proxies=127.0.0.1",
                "--ws-socket=/run/hbbr/ws.sock",
                "--ws-only=Y",
            ])
            .unwrap();
        assert_eq!(
            matches.get_one::<String>("port").map(String::as_str),
            Some("21127")
        );
        assert_eq!(
            matches.get_one::<String>("key").map(String::as_str),
            Some("-")
        );
        assert_eq!(
            matches
                .get_one::<String>("hbbr-metrics-port")
                .map(String::as_str),
            Some("9100")
        );
        assert_eq!(
            matches
                .get_one::<String>("metrics-addr")
                .map(String::as_str),
            Some("127.0.0.1")
        );
        assert_eq!(
            matches
                .get_one::<String>("trusted-proxies")
                .map(String::as_str),
            Some("127.0.0.1")
        );
        assert_eq!(
            matches.get_one::<String>("ws-socket").map(String::as_str),
            Some("/run/hbbr/ws.sock")
        );
        assert_eq!(
            matches.get_one::<String>("ws-only").map(String::as_str),
            Some("Y")
        );
    }

    #[test]
    fn omitted_options_do_not_override_environment() {
        let matches = command().try_get_matches_from(["hbbr"]).unwrap();
        assert!(matches.get_one::<String>("port").is_none());
        assert!(matches.get_one::<String>("key").is_none());
        assert!(matches.get_one::<String>("hbbr-metrics-port").is_none());
        assert!(matches.get_one::<String>("metrics-addr").is_none());
        assert!(matches.get_one::<String>("trusted-proxies").is_none());
        assert!(matches.get_one::<String>("ws-socket").is_none());
        assert!(matches.get_one::<String>("ws-only").is_none());
    }

    #[test]
    fn cli_trusted_proxies_overrides_hyphenated_env() {
        let matches = command()
            .try_get_matches_from(["hbbr", "--trusted-proxies=127.0.0.1"])
            .unwrap();
        // `.env` is loaded before the command line and may use the canonical
        // hyphenated spelling, which wins over the underscore alias.
        let mut env = std::collections::HashMap::from([(
            "TRUSTED-PROXIES".to_owned(),
            "10.0.0.0/8".to_owned(),
        )]);
        env.extend(common::cli_env_overrides(&matches));
        let lookup = |key: &str| env.get(key).cloned();
        assert_eq!(
            common::resolve_arg("trusted-proxies", String::new(), lookup),
            "127.0.0.1"
        );
    }
}
