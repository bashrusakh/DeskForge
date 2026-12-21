// https://tools.ietf.org/rfc/rfc5128.txt
// https://blog.csdn.net/bytxl/article/details/44344855

use clap::Arg;
use flexi_logger::*;
use hbb_common::{bail, config::RENDEZVOUS_PORT, ResultType};
use hbbs::{common::*, *};

const RMEM: usize = 0;

fn main() -> ResultType<()> {
    let _logger = Logger::try_with_env_or_str("info")?
        .log_to_stdout()
        .format(opt_format)
        .write_mode(WriteMode::Async)
        .start()?;
    init_args(args(), "hbbs", "RustDesk ID/Rendezvous Server");
    let port = get_arg_or("port", RENDEZVOUS_PORT.to_string()).parse::<i32>()?;
    if port < 3 {
        bail!("Invalid port");
    }
    let rmem = get_arg("rmem").parse::<usize>().unwrap_or(RMEM);
    let serial: i32 = get_arg("serial").parse().unwrap_or(0);
    RendezvousServer::start(port, serial, &get_arg_or("key", "-".to_owned()), rmem)?;
    Ok(())
}

fn args() -> [Arg; 17] {
    [
        Arg::new("config")
            .short('c')
            .long("config")
            .value_name("FILE")
            .help("Sets a custom config file"),
        Arg::new("port")
            .short('p')
            .long("port")
            .value_name("NUMBER")
            .help("Sets the listening port (default: 21116)"),
        Arg::new("serial")
            .short('s')
            .long("serial")
            .value_name("NUMBER")
            .help("Sets configure update serial number (default: 0)"),
        Arg::new("rendezvous-servers")
            .short('R')
            .long("rendezvous-servers")
            .value_name("HOSTS")
            .help("Sets rendezvous servers, separated by comma"),
        Arg::new("software-url")
            .short('u')
            .long("software-url")
            .value_name("URL")
            .help("Sets download url of RustDesk software of newest version"),
        Arg::new("relay-servers")
            .short('r')
            .long("relay-servers")
            .value_name("HOST")
            .help("Sets the default relay servers, separated by comma"),
        Arg::new("rmem")
            .short('M')
            .long("rmem")
            .value_name("NUMBER")
            .help("Sets UDP recv buffer size (default: 0), set system rmem_max first, e.g., sudo sysctl -w net.core.rmem_max=52428800. vi /etc/sysctl.conf, net.core.rmem_max=52428800, sudo sysctl –p"),
        Arg::new("mask")
            .long("mask")
            .value_name("MASK")
            .help("Determine if the connection comes from LAN, e.g. 192.168.0.0/16"),
        Arg::new("key")
            .short('k')
            .long("key")
            .value_name("KEY")
            .help("Only allow the client with the same key"),
        Arg::new("must-login")
            .long("must-login")
            .value_name("Y|N")
            .help("Only allow the client with login"),
        Arg::new("require-kx-v1")
            .long("require-kx-v1")
            .value_name("Y|N")
            .help("Refuse legacy key-exchange v0 and require clients that support v1"),
        Arg::new("stun")
            .long("stun")
            .value_name("Y|N")
            .help("Answer STUN Binding requests on the UDP port"),
        Arg::new("hbbs-metrics-port")
            .long("metrics-port")
            .value_name("NUMBER")
            .help("Sets the Prometheus metrics and health endpoint port (default: disabled)"),
        Arg::new("metrics-addr")
            .long("metrics-addr")
            .value_name("IP")
            .help("Sets the metrics listen address (default: 0.0.0.0 when enabled)"),
        Arg::new("trusted-proxies")
            .long("trusted-proxies")
            .value_name("LIST")
            .help("Trust X-Real-IP/X-Forwarded-For only from these proxy IPs or CIDRs, separated by comma (default: none)"),
        Arg::new("ws-socket")
            .long("ws-socket")
            .value_name("PATH")
            .help("Serves the WebSocket endpoint on a unix socket instead of TCP"),
        Arg::new("ws-only")
            .long("ws-only")
            .value_name("Y|N")
            .help("Opens only the WebSocket endpoint, without native TCP/UDP listeners"),
    ]
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::Command;

    #[test]
    fn cli_preserves_existing_options() {
        let matches = Command::new("hbbs")
            .args(args())
            .try_get_matches_from([
                "hbbs",
                "-c",
                "custom.ini",
                "-p",
                "21126",
                "-s",
                "7",
                "-R",
                "one,two",
                "-u",
                "https://example.com",
                "-r",
                "relay",
                "-M",
                "4096",
                "--mask",
                "192.168.0.0/16",
                "-k",
                "-",
                "--must-login=Y",
                "--require-kx-v1=Y",
                "--stun=Y",
                "--metrics-port",
                "9100",
                "--metrics-addr",
                "127.0.0.1",
                "--trusted-proxies=127.0.0.1,10.0.0.0/8",
                "--ws-socket=/run/hbbs/ws.sock",
                "--ws-only=Y",
            ])
            .unwrap();
        for (name, value) in [
            ("config", "custom.ini"),
            ("port", "21126"),
            ("serial", "7"),
            ("rendezvous-servers", "one,two"),
            ("software-url", "https://example.com"),
            ("relay-servers", "relay"),
            ("rmem", "4096"),
            ("mask", "192.168.0.0/16"),
            ("key", "-"),
            ("must-login", "Y"),
            ("require-kx-v1", "Y"),
            ("stun", "Y"),
            ("hbbs-metrics-port", "9100"),
            ("metrics-addr", "127.0.0.1"),
            ("trusted-proxies", "127.0.0.1,10.0.0.0/8"),
            ("ws-socket", "/run/hbbs/ws.sock"),
            ("ws-only", "Y"),
        ] {
            assert_eq!(
                matches.get_one::<String>(name).map(String::as_str),
                Some(value)
            );
        }
    }

    #[test]
    fn omitted_options_do_not_override_environment() {
        let matches = Command::new("hbbs")
            .args(args())
            .try_get_matches_from(["hbbs"])
            .unwrap();
        assert!(args()
            .iter()
            .all(|arg| matches.get_one::<String>(arg.get_id().as_str()).is_none()));
    }
}
