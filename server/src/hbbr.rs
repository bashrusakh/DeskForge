use clap::{Arg, Command};
pub mod command_line;
mod common;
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
    // The ID server maps CLI arguments to the environment in init_args; keep
    // the same precedence for the relay's shared option after loading .env.
    if let Some(value) = matches.get_one::<String>("trusted-proxies") {
        std::env::set_var("TRUSTED_PROXIES", value);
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
            Arg::new("trusted-proxies")
                .long("trusted-proxies")
                .value_name("LIST")
                .help("Trust X-Real-IP/X-Forwarded-For only from these proxy IPs or CIDRs, separated by comma (default: none)"),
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
                "--trusted-proxies=127.0.0.1",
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
                .get_one::<String>("trusted-proxies")
                .map(String::as_str),
            Some("127.0.0.1")
        );
    }

    #[test]
    fn omitted_options_do_not_override_environment() {
        let matches = command().try_get_matches_from(["hbbr"]).unwrap();
        assert!(matches.get_one::<String>("port").is_none());
        assert!(matches.get_one::<String>("key").is_none());
        assert!(matches.get_one::<String>("trusted-proxies").is_none());
    }
}
