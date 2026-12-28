//! Shared grammar for the loopback control commands accepted by hbbs and hbbr.
//!
//! Both daemons read at most 1024 bytes from a loopback TCP connection and
//! answer on the same connection. The Go API in `api/service/serverCmd.go`
//! mirrors this grammar before it dials, so keep the two in sync.
//!
//! ```text
//! line     := command [ SP argument { SP argument } ]   ; at most 1024 UTF-8 bytes
//! command  := 1*( ALPHA / DIGIT / "-" )                  ; at most 64 bytes
//! argument := token
//! token    := 1*( printable, non-space character )       ; no control characters
//! ```
//!
//! Tokens are separated by exactly one ASCII space. Leading and trailing
//! ASCII whitespace is ignored, matching the historical `trim().split(' ')`
//! parser (so a manual `echo h | nc` newline still works), but an empty token
//! from two consecutive spaces and any other whitespace are rejected. Invalid
//! UTF-8 and unknown commands produce an empty response, as before.
//!
//! Values:
//! - `IP`: IPv4 or IPv6 address accepted by [`std::net::IpAddr`].
//! - `IP-list`: `IP` entries joined by `|`.
//! - `index`: decimal digits, value at most [`MAX_INDEX`].
//! - `peer-id`: 1..=[`MAX_PEER_ID_BYTES`] characters from `A-Z a-z 0-9 . _ -`.
//! - `guid`: exactly [`PEER_GUID_CHARS`] hexadecimal characters (16 bytes).
//! - `0|1`: registration status flag; `0` enables, `1` disables.
//! - `offset`: decimal digits, value at most [`MAX_PEER_LIST_OFFSET`].
//! - `limit`: decimal digits, value 1..=[`MAX_PEER_LIST_LIMIT`].
//! - `host-list`: comma-separated entries, each 1..=[`MAX_HOST_BYTES`]
//!   characters from `A-Z a-z 0-9 . _ : - [ ]`.
//! - `rate`: non-negative decimal (digits, optionally `.` and digits), at most
//!   16 characters and at most [`MAX_RATE`] (Mb/s).
//! - `seconds`: decimal digits, at most [`MAX_SECONDS`].
//! - `uuid`: 1..=[`MAX_RELAY_UUID_BYTES`] printable non-space ASCII bytes
//!   (relay session uuid; a lookup key, not a credential).
//! - `subject-id`: decimal digits, value at most `u32::MAX` (operator id).
//! - `Y/N`: `Y` or `N`, case-insensitive.
//!
//! hbbs (ID server) commands:
//!
//! ```text
//! h
//! peer-counts
//! metrics
//! limits | l
//! peer-get id <peer-id> | peer-get guid <guid>
//! peer-list <offset> <limit>
//! peer-list-lean <offset> <limit>
//! peer-status <guid> <0|1>
//! peer-delete <guid>
//! peer-deploy-receipt 1 <guid>
//! relay-servers | rs                     [host-list]
//! ip-blocker | ib                        [selector] ["-"]
//! ip-changes | ic                        [selector] ["-"]
//! always-use-relay | aur                  [Y|N]
//! must-login | ml                         [Y|N]
//! test-geo | tg                           IP [IP]
//!
//! selector := index | IP        (ib)
//! selector := index | peer-id   (ic)
//! ```
//!
//! hbbr (relay server) commands:
//!
//! ```text
//! h
//! metrics
//! limits | l
//! usage | u
//! blacklist-add | ba                     [IP-list]
//! blacklist-remove | br                  ["all" | IP-list]
//! blacklist | b                          [IP]
//! blocklist-add | Ba                     [IP-list]
//! blocklist-remove | Br                  ["all" | IP-list]
//! blocklist | B                          [IP]
//! downgrade-threshold | dt               [rate]
//! downgrade-start-check | t              [seconds]
//! limit-speed | ls                       [rate]
//! total-bandwidth | tb                   [rate]
//! single-bandwidth | sb                  [rate]
//! relay-grant <uuid> <guid> <subject-id>
//! relay-grant <uuid> <guid> <subject-id>  <class> <scope> <channels> <bandwidth>
//! ```
//!
//! `relay-grant` is internal: HBBS pushes it to the relay command port after it
//! authorized a relay attempt, and HBBR consumes the grant when the two legs
//! pair. It is not an admin or API command and is answered with exactly `OK`
//! or `ERROR`.
//!
//! The extended grant carries the bounded commercial context of the admission
//! answer; the three-field form is the legacy line and stays valid:
//!
//! - `class`: `free` or `pro`.
//! - `scope`: `-`, or 1..=[`MAX_RELAY_SCOPE_BYTES`] characters from
//!   `A-Z a-z 0-9 . _ : -`.
//! - `channels`: `-`, or decimal digits 1..=[`MAX_RELAY_CHANNELS`].
//! - `bandwidth`: `-`, or decimal digits 1..=[`MAX_RELAY_BANDWIDTH_KBPS`]
//!   (kbit/s).
//!
//! A Pro context requires a scope (never grant Pro on doubt) and an unscoped
//! context cannot carry a channel cap (the anonymous pool cap is HBBR's own
//! configuration). `-` is the only spelling of "no cap": zero is rejected.

use std::net::IpAddr;

/// Bytes read from one loopback connection.
pub const MAX_LINE_BYTES: usize = 1024;
/// Longest accepted command name.
pub const MAX_COMMAND_BYTES: usize = 64;
/// Longest accepted peer id.
pub const MAX_PEER_ID_BYTES: usize = 128;
/// Longest accepted host name in a relay-server list entry.
pub const MAX_HOST_BYTES: usize = 253;
/// Longest accepted relay session uuid.
pub const MAX_RELAY_UUID_BYTES: usize = 64;
/// Longest accepted commercial relay scope id.
pub const MAX_RELAY_SCOPE_BYTES: usize = 64;
/// Largest accepted concurrent relay pair cap.
pub const MAX_RELAY_CHANNELS: u32 = 1_000_000;
/// Largest accepted per-pair relay bandwidth cap in kbit/s.
pub const MAX_RELAY_BANDWIDTH_KBPS: u32 = 1_000_000_000;
/// Largest accepted list/offset index.
pub const MAX_INDEX: u32 = 10_000_000;
/// Length of a textual GUID: 16 bytes as hexadecimal.
pub const PEER_GUID_CHARS: usize = 32;
/// Largest accepted `peer-list` offset.
pub const MAX_PEER_LIST_OFFSET: u32 = 1_000_000_000;
/// Largest accepted `peer-list` limit; one page of bounded items stays far
/// below the 1 MiB command-response cap.
pub const MAX_PEER_LIST_LIMIT: u32 = 500;
/// Largest accepted rate or threshold in Mb/s.
pub const MAX_RATE: f64 = 1_000_000.0;
/// Largest accepted duration in seconds.
pub const MAX_SECONDS: u64 = 1_000_000;
/// Longest accepted textual IP address.
const MAX_IP_BYTES: usize = 64;
/// Longest accepted textual rate.
const MAX_RATE_BYTES: usize = 16;

/// Why a control command line was rejected.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ParseError {
    Empty,
    TooLong,
    InvalidUtf8,
    ControlCharacter,
    InvalidWhitespace,
    EmptyToken,
    MissingArgument,
    TooManyArguments,
    InvalidCommand,
    InvalidArgument,
    InvalidIp,
    InvalidPeerId,
    InvalidGuid,
    InvalidNumber,
    InvalidYesNo,
    InvalidHostList,
}

/// A lexically valid command line: a command name and single-space-separated
/// arguments with no empty tokens and no control characters.
#[derive(Debug)]
pub struct CommandLine<'a> {
    name: &'a str,
    args: Vec<&'a str>,
}

impl<'a> CommandLine<'a> {
    /// Parse one already-decoded control line.
    pub fn parse(line: &'a str) -> Result<Self, ParseError> {
        if line.len() > MAX_LINE_BYTES {
            return Err(ParseError::TooLong);
        }
        let line = line.trim_matches(|c: char| c.is_ascii_whitespace());
        if line.is_empty() {
            return Err(ParseError::Empty);
        }
        if line.chars().any(char::is_control) {
            return Err(ParseError::ControlCharacter);
        }
        if line.chars().any(|c| c.is_whitespace() && c != ' ') {
            return Err(ParseError::InvalidWhitespace);
        }
        let mut parts = line.split(' ');
        let name = parts.next().unwrap_or_default();
        if name.is_empty()
            || name.len() > MAX_COMMAND_BYTES
            || !name.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-')
        {
            return Err(ParseError::InvalidCommand);
        }
        let args: Vec<&str> = parts.collect();
        if args.iter().any(|arg| arg.is_empty()) {
            return Err(ParseError::EmptyToken);
        }
        Ok(Self { name, args })
    }

    /// Command name (the first token).
    pub fn name(&self) -> &'a str {
        self.name
    }

    /// Arguments after the command name.
    pub fn args(&self) -> &[&'a str] {
        &self.args
    }

    /// Require `min..=max` arguments and return them.
    pub fn expect_args(&self, min: usize, max: usize) -> Result<&[&'a str], ParseError> {
        if self.args.len() < min {
            Err(ParseError::MissingArgument)
        } else if self.args.len() > max {
            Err(ParseError::TooManyArguments)
        } else {
            Ok(&self.args)
        }
    }
}

/// Parse an IPv4/IPv6 address.
pub fn parse_ip(value: &str) -> Result<IpAddr, ParseError> {
    if value.is_empty() || value.len() > MAX_IP_BYTES {
        return Err(ParseError::InvalidIp);
    }
    value.parse().map_err(|_| ParseError::InvalidIp)
}

/// Parse a bounded, non-negative list/offset index.
pub fn parse_index(value: &str) -> Result<u32, ParseError> {
    if value.is_empty() || !value.bytes().all(|b| b.is_ascii_digit()) {
        return Err(ParseError::InvalidNumber);
    }
    let index: u32 = value.parse().map_err(|_| ParseError::InvalidNumber)?;
    if index > MAX_INDEX {
        return Err(ParseError::InvalidNumber);
    }
    Ok(index)
}

/// Parse a bounded, non-negative decimal rate.
pub fn parse_rate(value: &str) -> Result<f64, ParseError> {
    if value.len() > MAX_RATE_BYTES || !is_decimal(value) {
        return Err(ParseError::InvalidNumber);
    }
    let rate: f64 = value.parse().map_err(|_| ParseError::InvalidNumber)?;
    if !rate.is_finite() || rate > MAX_RATE {
        return Err(ParseError::InvalidNumber);
    }
    Ok(rate)
}

/// Parse a bounded, non-negative number of seconds.
pub fn parse_seconds(value: &str) -> Result<u64, ParseError> {
    if value.is_empty() || !value.bytes().all(|b| b.is_ascii_digit()) {
        return Err(ParseError::InvalidNumber);
    }
    let seconds: u64 = value.parse().map_err(|_| ParseError::InvalidNumber)?;
    if seconds > MAX_SECONDS {
        return Err(ParseError::InvalidNumber);
    }
    Ok(seconds)
}

/// Parse `Y`/`N`, case-insensitive.
pub fn parse_yes_no(value: &str) -> Result<bool, ParseError> {
    if value.eq_ignore_ascii_case("y") {
        Ok(true)
    } else if value.eq_ignore_ascii_case("n") {
        Ok(false)
    } else {
        Err(ParseError::InvalidYesNo)
    }
}

/// Parse a bounded peer id with a safe character set.
pub fn parse_peer_id(value: &str) -> Result<&str, ParseError> {
    if value.is_empty()
        || value.len() > MAX_PEER_ID_BYTES
        || !value
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
    {
        return Err(ParseError::InvalidPeerId);
    }
    Ok(value)
}

/// Parse a 16-byte GUID from exactly [`PEER_GUID_CHARS`] hexadecimal
/// characters. Upper- and lower-case digits are accepted; responses always
/// render the GUID in lower case.
pub fn parse_peer_guid(value: &str) -> Result<[u8; 16], ParseError> {
    let bytes = value.as_bytes();
    if bytes.len() != PEER_GUID_CHARS {
        return Err(ParseError::InvalidGuid);
    }
    let mut guid = [0u8; 16];
    for (i, byte) in guid.iter_mut().enumerate() {
        let high = hex_digit(bytes[2 * i]).ok_or(ParseError::InvalidGuid)?;
        let low = hex_digit(bytes[2 * i + 1]).ok_or(ParseError::InvalidGuid)?;
        *byte = (high << 4) | low;
    }
    Ok(guid)
}

/// Parse a relay session uuid: 1..=[`MAX_RELAY_UUID_BYTES`] printable
/// non-space ASCII bytes. The uuid is only a lookup key and is never echoed,
/// but rejecting spaces and control bytes keeps one command on one line and
/// cannot inject another command token.
pub fn parse_relay_uuid(value: &str) -> Result<&str, ParseError> {
    if value.is_empty()
        || value.len() > MAX_RELAY_UUID_BYTES
        || !value.bytes().all(|b| b.is_ascii_graphic())
    {
        return Err(ParseError::InvalidArgument);
    }
    Ok(value)
}

/// Parse a decimal subject (operator) id in `0..=u32::MAX`.
pub fn parse_subject_id(value: &str) -> Result<u32, ParseError> {
    if value.is_empty() || !value.bytes().all(|b| b.is_ascii_digit()) {
        return Err(ParseError::InvalidNumber);
    }
    value.parse().map_err(|_| ParseError::InvalidNumber)
}

/// Parse an opaque commercial scope id: 1..=[`MAX_RELAY_SCOPE_BYTES`]
/// characters from `A-Z a-z 0-9 . _ : -`. It is a bounded counter key, never a
/// credential, so spaces and control bytes are rejected.
pub fn parse_relay_scope(value: &str) -> Result<&str, ParseError> {
    if value.is_empty()
        || value.len() > MAX_RELAY_SCOPE_BYTES
        || !value
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'-'))
    {
        return Err(ParseError::InvalidArgument);
    }
    Ok(value)
}

/// Parse one bounded positive relay cap (`channels` or `bandwidth`). Zero is
/// "no cap" and is represented by the `-` placeholder, never by 0.
pub fn parse_relay_cap(value: &str, max: u32) -> Result<u32, ParseError> {
    if value.is_empty() || !value.bytes().all(|b| b.is_ascii_digit()) {
        return Err(ParseError::InvalidNumber);
    }
    let cap: u32 = value.parse().map_err(|_| ParseError::InvalidNumber)?;
    if cap == 0 || cap > max {
        return Err(ParseError::InvalidNumber);
    }
    Ok(cap)
}

/// Commercial class of one relay grant.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum RelayGrantClass {
    Free,
    Pro,
}

impl RelayGrantClass {
    /// The wire spelling.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Free => "free",
            Self::Pro => "pro",
        }
    }

    /// Parse the bounded wire spelling.
    pub fn parse(value: &str) -> Result<Self, ParseError> {
        match value {
            "free" => Ok(Self::Free),
            "pro" => Ok(Self::Pro),
            _ => Err(ParseError::InvalidArgument),
        }
    }
}

/// Bounded commercial context of one relay grant, copied from the admission
/// answer. `scope` is the counter key: `None` is the shared anonymous pool.
/// `channels`/`bandwidth_kbps` are `None` when there is no commercial cap.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct RelayGrantContext {
    pub class: RelayGrantClass,
    pub scope: Option<String>,
    pub channels: Option<u32>,
    pub bandwidth_kbps: Option<u32>,
}

fn hex_digit(byte: u8) -> Option<u8> {
    match byte {
        b'0'..=b'9' => Some(byte - b'0'),
        b'a'..=b'f' => Some(byte - b'a' + 10),
        b'A'..=b'F' => Some(byte - b'A' + 10),
        _ => None,
    }
}

/// Parse the `peer-status` flag: `0` enables the registration, `1` disables
/// it. Returns whether it is disabled.
pub fn parse_peer_status_flag(value: &str) -> Result<bool, ParseError> {
    match value {
        "0" => Ok(false),
        "1" => Ok(true),
        _ => Err(ParseError::InvalidArgument),
    }
}

/// Parse a `peer-list` offset: decimal digits at most [`MAX_PEER_LIST_OFFSET`].
pub fn parse_peer_list_offset(value: &str) -> Result<u32, ParseError> {
    let offset = parse_u32_digits(value)?;
    if offset > MAX_PEER_LIST_OFFSET {
        return Err(ParseError::InvalidNumber);
    }
    Ok(offset)
}

/// Parse a `peer-list` limit: decimal digits 1..=[`MAX_PEER_LIST_LIMIT`].
pub fn parse_peer_list_limit(value: &str) -> Result<u32, ParseError> {
    let limit = parse_u32_digits(value)?;
    if limit == 0 || limit > MAX_PEER_LIST_LIMIT {
        return Err(ParseError::InvalidNumber);
    }
    Ok(limit)
}

fn parse_u32_digits(value: &str) -> Result<u32, ParseError> {
    if value.is_empty() || !value.bytes().all(|b| b.is_ascii_digit()) {
        return Err(ParseError::InvalidNumber);
    }
    value.parse().map_err(|_| ParseError::InvalidNumber)
}

/// Parse a comma-separated host list with a safe character set.
pub fn parse_host_list(value: &str) -> Result<&str, ParseError> {
    for host in value.split(',') {
        if host.is_empty()
            || host.len() > MAX_HOST_BYTES
            || !host.bytes().all(|b| {
                b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'-' | b'[' | b']')
            })
        {
            return Err(ParseError::InvalidHostList);
        }
    }
    Ok(value)
}

/// Parse one or more `|`-separated IP addresses.
pub fn parse_ip_list(value: &str) -> Result<&str, ParseError> {
    for ip in value.split('|') {
        parse_ip(ip)?;
    }
    Ok(value)
}

/// `all` or one or more `|`-separated IP addresses.
fn parse_ip_list_or_all(value: &str) -> Result<(), ParseError> {
    if value == "all" {
        Ok(())
    } else {
        parse_ip_list(value).map(|_| ())
    }
}

/// Parsed hbbs (ID server) command.
#[derive(Debug, PartialEq)]
pub enum IdCommand<'a> {
    Help,
    RelayConfig,
    RelayServers(Option<&'a str>),
    IpBlocker(IpBlockerCommand<'a>),
    IpChanges(IpChangesCommand<'a>),
    AlwaysUseRelay(Option<bool>),
    TestGeo(IpAddr, Option<IpAddr>),
    MustLogin(Option<bool>),
    PeerCounts,
    /// Aggregate runtime counters as one JSON line.
    Metrics,
    /// Current admission limits and per-IP usage.
    Limits,
    PeerGet(PeerGetCommand<'a>),
    PeerList(PeerListCommand),
    /// One page without the whole-table total and online count.
    PeerListLean(PeerListCommand),
    /// Persisted registration status change: `disabled` is the new marker.
    PeerStatus {
        guid: [u8; 16],
        disabled: bool,
    },
    /// Remove one persisted registration by GUID.
    PeerDelete([u8; 16]),
    /// Read the stored v1 deployment receipt for one registration GUID.
    PeerDeployReceipt([u8; 16]),
}

/// Parsed `peer-get` selector and value.
#[derive(Debug, PartialEq)]
pub enum PeerGetCommand<'a> {
    /// Look up one registration by peer id.
    Id(&'a str),
    /// Look up one registration by its 16-byte GUID.
    Guid([u8; 16]),
}

/// Parsed `peer-list` paging window.
#[derive(Debug, PartialEq)]
pub struct PeerListCommand {
    pub offset: u32,
    pub limit: u32,
}

/// Parsed `ip-blocker`/`ib` command.
#[derive(Debug, PartialEq)]
pub enum IpBlockerCommand<'a> {
    /// List at most ten entries starting at this offset.
    List(usize),
    /// Inspect one IP entry, optionally removing it.
    Ip(&'a str, bool),
}

/// Parsed `ip-changes`/`ic` command.
#[derive(Debug, PartialEq)]
pub enum IpChangesCommand<'a> {
    /// List at most ten entries starting at this offset.
    List(usize),
    /// Inspect one peer entry, optionally removing it.
    Peer(&'a str, bool),
}

/// Parse an hbbs control line into its typed command.
pub fn parse_id_command(line: &str) -> Result<IdCommand<'_>, ParseError> {
    let line = CommandLine::parse(line)?;
    let command = match line.name() {
        "h" => {
            line.expect_args(0, 0)?;
            IdCommand::Help
        }
        "peer-counts" => {
            line.expect_args(0, 0)?;
            IdCommand::PeerCounts
        }
        "metrics" => {
            line.expect_args(0, 0)?;
            IdCommand::Metrics
        }
        "limits" | "l" => {
            line.expect_args(0, 0)?;
            IdCommand::Limits
        }
        "peer-get" => {
            let args = line.expect_args(2, 2)?;
            let command = match args[0] {
                "id" => PeerGetCommand::Id(parse_peer_id(args[1])?),
                "guid" => PeerGetCommand::Guid(parse_peer_guid(args[1])?),
                _ => return Err(ParseError::InvalidArgument),
            };
            IdCommand::PeerGet(command)
        }
        "peer-list" => {
            let args = line.expect_args(2, 2)?;
            IdCommand::PeerList(PeerListCommand {
                offset: parse_peer_list_offset(args[0])?,
                limit: parse_peer_list_limit(args[1])?,
            })
        }
        "peer-list-lean" => {
            let args = line.expect_args(2, 2)?;
            IdCommand::PeerListLean(PeerListCommand {
                offset: parse_peer_list_offset(args[0])?,
                limit: parse_peer_list_limit(args[1])?,
            })
        }
        "peer-status" => {
            let args = line.expect_args(2, 2)?;
            IdCommand::PeerStatus {
                guid: parse_peer_guid(args[0])?,
                disabled: parse_peer_status_flag(args[1])?,
            }
        }
        "peer-delete" => {
            let args = line.expect_args(1, 1)?;
            IdCommand::PeerDelete(parse_peer_guid(args[0])?)
        }
        "peer-deploy-receipt" => {
            let args = line.expect_args(2, 2)?;
            if args[0] != "1" {
                return Err(ParseError::InvalidArgument);
            }
            IdCommand::PeerDeployReceipt(parse_peer_guid(args[1])?)
        }
        "relay-config" | "rsc" => {
            line.expect_args(0, 0)?;
            IdCommand::RelayConfig
        }
        "relay-servers" | "rs" => match line.expect_args(0, 1)?.first() {
            None => IdCommand::RelayServers(None),
            Some(hosts) => {
                parse_host_list(hosts)?;
                IdCommand::RelayServers(Some(hosts))
            }
        },
        "ip-blocker" | "ib" => {
            let args = line.expect_args(0, 2)?;
            let command = match args {
                [] => IpBlockerCommand::List(0),
                [first] => ip_blocker_selector(first, false)?,
                [first, second] => {
                    if *second != "-" {
                        return Err(ParseError::InvalidArgument);
                    }
                    ip_blocker_selector(first, true)?
                }
                _ => return Err(ParseError::TooManyArguments),
            };
            IdCommand::IpBlocker(command)
        }
        "ip-changes" | "ic" => {
            let args = line.expect_args(0, 2)?;
            let command = match args {
                [] => IpChangesCommand::List(0),
                [first] => ip_changes_selector(first, false)?,
                [first, second] => {
                    if *second != "-" {
                        return Err(ParseError::InvalidArgument);
                    }
                    ip_changes_selector(first, true)?
                }
                _ => return Err(ParseError::TooManyArguments),
            };
            IdCommand::IpChanges(command)
        }
        "always-use-relay" | "aur" => match line.expect_args(0, 1)?.first().copied() {
            Some(value) => IdCommand::AlwaysUseRelay(Some(parse_yes_no(value)?)),
            None => IdCommand::AlwaysUseRelay(None),
        },
        "must-login" | "ml" => match line.expect_args(0, 1)?.first().copied() {
            Some(value) => IdCommand::MustLogin(Some(parse_yes_no(value)?)),
            None => IdCommand::MustLogin(None),
        },
        "test-geo" | "tg" => {
            let args = line.expect_args(1, 2)?;
            let a = parse_ip(args[0])?;
            let b = match args.get(1) {
                Some(value) => Some(parse_ip(value)?),
                None => None,
            };
            IdCommand::TestGeo(a, b)
        }
        _ => return Err(ParseError::InvalidCommand),
    };
    Ok(command)
}

fn ip_blocker_selector(value: &str, remove: bool) -> Result<IpBlockerCommand<'_>, ParseError> {
    match parse_index(value) {
        Ok(index) => Ok(IpBlockerCommand::List(index as usize)),
        Err(_) => {
            parse_ip(value)?;
            Ok(IpBlockerCommand::Ip(value, remove))
        }
    }
}

fn ip_changes_selector(value: &str, remove: bool) -> Result<IpChangesCommand<'_>, ParseError> {
    match parse_index(value) {
        Ok(index) => Ok(IpChangesCommand::List(index as usize)),
        Err(_) => {
            parse_peer_id(value)?;
            Ok(IpChangesCommand::Peer(value, remove))
        }
    }
}

/// Parse one raw hbbs control payload, rejecting invalid UTF-8.
pub fn parse_id_command_bytes(bytes: &[u8]) -> Result<IdCommand<'_>, ParseError> {
    let line = std::str::from_utf8(bytes).map_err(|_| ParseError::InvalidUtf8)?;
    parse_id_command(line)
}

/// Parsed hbbr (relay server) command.
#[derive(Debug, PartialEq)]
pub enum RelayCommand<'a> {
    Help,
    /// Aggregate runtime counters as one JSON line.
    Metrics,
    /// Current admission limits and per-IP usage.
    Limits,
    Usage,
    /// `None` lists the set; `Some(ip)` queries one entry.
    Blacklist(Option<&'a str>),
    BlacklistAdd(Option<&'a str>),
    BlacklistRemove(Option<&'a str>),
    Blocklist(Option<&'a str>),
    BlocklistAdd(Option<&'a str>),
    BlocklistRemove(Option<&'a str>),
    /// `None` reads the current value; `Some(value)` updates it.
    DowngradeThreshold(Option<f64>),
    DowngradeStartCheck(Option<u64>),
    LimitSpeed(Option<f64>),
    TotalBandwidth(Option<f64>),
    SingleBandwidth(Option<f64>),
    /// Internal HBBS push: authorize one relay session uuid for a target
    /// registration and subject. Answered with `OK` or `ERROR`.
    RelayGrant {
        uuid: &'a str,
        target_guid: [u8; 16],
        subject_id: u32,
        /// `None` is the legacy line: no commercial context and no caps.
        commercial: Option<RelayGrantContext>,
    },
}

/// Parse an hbbr control line into its typed command.
pub fn parse_relay_command(line: &str) -> Result<RelayCommand<'_>, ParseError> {
    let line = CommandLine::parse(line)?;
    if line.name() == "relay-grant" {
        let args = line.expect_args(3, 7)?;
        let commercial = match args.len() {
            // The legacy line carries no commercial context.
            3 => None,
            7 => {
                let class = RelayGrantClass::parse(args[3])?;
                let scope = match args[4] {
                    "-" => None,
                    value => Some(parse_relay_scope(value)?.to_owned()),
                };
                // Never grant Pro on doubt: a Pro claim needs its scope.
                if class == RelayGrantClass::Pro && scope.is_none() {
                    return Err(ParseError::InvalidArgument);
                }
                let channels = match args[5] {
                    "-" => None,
                    value => Some(parse_relay_cap(value, MAX_RELAY_CHANNELS)?),
                };
                // The anonymous pool's cap is HBBR's own configuration: a
                // grant may not override it.
                if scope.is_none() && channels.is_some() {
                    return Err(ParseError::InvalidArgument);
                }
                let bandwidth_kbps = match args[6] {
                    "-" => None,
                    value => Some(parse_relay_cap(value, MAX_RELAY_BANDWIDTH_KBPS)?),
                };
                Some(RelayGrantContext {
                    class,
                    scope,
                    channels,
                    bandwidth_kbps,
                })
            }
            // Anything between the legacy and the complete extended form is
            // ambiguous: reject it instead of guessing a field position.
            _ => return Err(ParseError::InvalidArgument),
        };
        return Ok(RelayCommand::RelayGrant {
            uuid: parse_relay_uuid(args[0])?,
            target_guid: parse_peer_guid(args[1])?,
            subject_id: parse_subject_id(args[2])?,
            commercial,
        });
    }
    let arg = single_arg(&line)?;
    let command = match line.name() {
        "h" => {
            line.expect_args(0, 0)?;
            RelayCommand::Help
        }
        "metrics" => {
            line.expect_args(0, 0)?;
            RelayCommand::Metrics
        }
        "limits" | "l" => {
            line.expect_args(0, 0)?;
            RelayCommand::Limits
        }
        "usage" | "u" => {
            line.expect_args(0, 0)?;
            RelayCommand::Usage
        }
        "blacklist-add" | "ba" => {
            if let Some(value) = arg {
                parse_ip_list(value)?;
            }
            RelayCommand::BlacklistAdd(arg)
        }
        "blacklist-remove" | "br" => {
            if let Some(value) = arg {
                parse_ip_list_or_all(value)?;
            }
            RelayCommand::BlacklistRemove(arg)
        }
        "blacklist" | "b" => {
            if let Some(value) = arg {
                parse_ip(value)?;
            }
            RelayCommand::Blacklist(arg)
        }
        "blocklist-add" | "Ba" => {
            if let Some(value) = arg {
                parse_ip_list(value)?;
            }
            RelayCommand::BlocklistAdd(arg)
        }
        "blocklist-remove" | "Br" => {
            if let Some(value) = arg {
                parse_ip_list_or_all(value)?;
            }
            RelayCommand::BlocklistRemove(arg)
        }
        "blocklist" | "B" => {
            if let Some(value) = arg {
                parse_ip(value)?;
            }
            RelayCommand::Blocklist(arg)
        }
        "downgrade-threshold" | "dt" => {
            RelayCommand::DowngradeThreshold(optional_value(arg, parse_rate)?)
        }
        "downgrade-start-check" | "t" => {
            RelayCommand::DowngradeStartCheck(optional_value(arg, parse_seconds)?)
        }
        "limit-speed" | "ls" => RelayCommand::LimitSpeed(optional_value(arg, parse_rate)?),
        "total-bandwidth" | "tb" => RelayCommand::TotalBandwidth(optional_value(arg, parse_rate)?),
        "single-bandwidth" | "sb" => {
            RelayCommand::SingleBandwidth(optional_value(arg, parse_rate)?)
        }
        _ => return Err(ParseError::InvalidCommand),
    };
    Ok(command)
}

fn single_arg<'a>(line: &CommandLine<'a>) -> Result<Option<&'a str>, ParseError> {
    Ok(line.expect_args(0, 1)?.first().copied())
}

fn optional_value<T>(
    value: Option<&str>,
    parse: impl Fn(&str) -> Result<T, ParseError>,
) -> Result<Option<T>, ParseError> {
    value.map(parse).transpose()
}

/// Parse one raw hbbr control payload, rejecting invalid UTF-8.
pub fn parse_relay_command_bytes(bytes: &[u8]) -> Result<RelayCommand<'_>, ParseError> {
    let line = std::str::from_utf8(bytes).map_err(|_| ParseError::InvalidUtf8)?;
    parse_relay_command(line)
}

/// `digits [ "." digits ]`, the only number form accepted by the grammar.
fn is_decimal(value: &str) -> bool {
    let mut parts = value.split('.');
    let int = parts.next().unwrap_or_default();
    let frac = parts.next();
    parts.next().is_none()
        && !int.is_empty()
        && int.bytes().all(|b| b.is_ascii_digit())
        && frac.is_none_or(|f| !f.is_empty() && f.bytes().all(|b| b.is_ascii_digit()))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn tokenizes_canonical_lines() {
        let line = CommandLine::parse("h").unwrap();
        assert_eq!(line.name(), "h");
        assert_eq!(line.args(), &[] as &[&str]);
        let line = CommandLine::parse("tg 1.2.3.4 ::1").unwrap();
        assert_eq!(line.name(), "tg");
        assert_eq!(line.args(), &["1.2.3.4", "::1"]);
        assert_eq!(line.expect_args(1, 2).unwrap().len(), 2);
    }

    #[test]
    fn trims_only_outer_whitespace() {
        assert_eq!(CommandLine::parse("  h \n").unwrap().name(), "h");
        assert_eq!(CommandLine::parse("\th\t").unwrap().name(), "h");
        assert_eq!(
            CommandLine::parse("h  x").unwrap_err(),
            ParseError::EmptyToken
        );
        assert_eq!(
            CommandLine::parse("h\tx").unwrap_err(),
            ParseError::ControlCharacter
        );
        assert_eq!(
            CommandLine::parse("h\u{a0}").unwrap_err(),
            ParseError::InvalidWhitespace
        );
        assert_eq!(
            CommandLine::parse("h\u{a0}x").unwrap_err(),
            ParseError::InvalidWhitespace
        );
        assert_eq!(CommandLine::parse("   ").unwrap_err(), ParseError::Empty);
        assert_eq!(CommandLine::parse("").unwrap_err(), ParseError::Empty);
    }

    #[test]
    fn rejects_invalid_utf8_and_oversized_lines() {
        assert_eq!(
            parse_relay_command_bytes(&[b'h', 0xff]).unwrap_err(),
            ParseError::InvalidUtf8
        );
        let long = "h".to_owned() + &"x".repeat(MAX_LINE_BYTES);
        assert_eq!(CommandLine::parse(&long).unwrap_err(), ParseError::TooLong);
        let exact = "h".to_owned() + &" ".repeat(MAX_LINE_BYTES - 1);
        assert!(CommandLine::parse(&exact).is_ok());
    }

    #[test]
    fn rejects_invalid_command_names() {
        for line in ["h/x", "h$x", "h\u{7f}"] {
            assert!(CommandLine::parse(line).is_err(), "{line:?} accepted");
        }
        let long = "a".repeat(MAX_COMMAND_BYTES + 1);
        assert_eq!(
            CommandLine::parse(&long).unwrap_err(),
            ParseError::InvalidCommand
        );
    }

    #[test]
    fn validates_ips() {
        for value in ["1.2.3.4", "::1", "2001:db8::1", "::ffff:192.0.2.1"] {
            assert!(parse_ip(value).is_ok(), "{value:?} rejected");
        }
        for value in [
            "",
            "1.2.3.4 -",
            "1.2.3.4 ",
            " 1.2.3.4",
            "1.2.3",
            "example.com",
            "999.1.1.1",
        ] {
            assert_eq!(
                parse_ip(value).unwrap_err(),
                ParseError::InvalidIp,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn validates_indexes() {
        for value in ["0", "5", "010", "10000000"] {
            assert!(parse_index(value).is_ok(), "{value:?} rejected");
        }
        for value in ["", "-1", "+1", "1.5", "10000001", "999999999999999999999"] {
            assert_eq!(
                parse_index(value).unwrap_err(),
                ParseError::InvalidNumber,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn validates_rates() {
        for value in ["0", "1", "1.5", "0.25", "1000000"] {
            assert!(parse_rate(value).is_ok(), "{value:?} rejected");
        }
        for value in [
            "",
            "-1",
            "+1",
            "1e3",
            "NaN",
            "inf",
            "1.",
            ".5",
            "1..5",
            "1000000.5",
            "12345678901234567",
        ] {
            assert_eq!(
                parse_rate(value).unwrap_err(),
                ParseError::InvalidNumber,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn validates_seconds() {
        for value in ["0", "10", "1000000"] {
            assert!(parse_seconds(value).is_ok(), "{value:?} rejected");
        }
        for value in ["", "-1", "1.5", "1000001"] {
            assert_eq!(
                parse_seconds(value).unwrap_err(),
                ParseError::InvalidNumber,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn validates_yes_no() {
        assert!(parse_yes_no("Y").unwrap());
        assert!(parse_yes_no("y").unwrap());
        assert!(!parse_yes_no("N").unwrap());
        assert!(!parse_yes_no("n").unwrap());
        for value in ["", "yes", "1", "YY"] {
            assert_eq!(
                parse_yes_no(value).unwrap_err(),
                ParseError::InvalidYesNo,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn validates_peer_ids() {
        for value in ["abc123", "123456789", "a-b_c.d"] {
            assert!(parse_peer_id(value).is_ok(), "{value:?} rejected");
        }
        for value in ["", "a b", "a/b", "a;b"] {
            assert_eq!(
                parse_peer_id(value).unwrap_err(),
                ParseError::InvalidPeerId,
                "{value:?} accepted"
            );
        }
        let long = "a".repeat(MAX_PEER_ID_BYTES + 1);
        assert_eq!(parse_peer_id(&long).unwrap_err(), ParseError::InvalidPeerId);
    }

    #[test]
    fn validates_peer_guids() {
        assert_eq!(
            parse_peer_guid("0123456789abcdef0123456789abcdef").unwrap(),
            [
                0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab,
                0xcd, 0xef
            ]
        );
        assert!(parse_peer_guid("0123456789ABCDEF0123456789ABCDEF").is_ok());
        let non_hex = "0".repeat(30) + "\u{e9}"; // 32 bytes, not hexadecimal
        for value in [
            "",
            "0123456789abcdef0123456789abcde",
            "0123456789abcdef0123456789abcdef0",
            "0123456789abcdef0123456789abcdeg",
            "0123456789abcdef 123456789abcdef",
            non_hex.as_str(),
        ] {
            assert_eq!(
                parse_peer_guid(value).unwrap_err(),
                ParseError::InvalidGuid,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn validates_peer_status_flags() {
        assert!(!parse_peer_status_flag("0").unwrap());
        assert!(parse_peer_status_flag("1").unwrap());
        for value in ["", "2", "-1", "01", "y", "true"] {
            assert_eq!(
                parse_peer_status_flag(value).unwrap_err(),
                ParseError::InvalidArgument,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn validates_peer_list_windows() {
        for value in ["0", "10", "1000000000"] {
            assert!(parse_peer_list_offset(value).is_ok(), "{value:?} rejected");
        }
        for value in ["", "-1", "+1", "1.5", "1000000001", "99999999999999999999"] {
            assert_eq!(
                parse_peer_list_offset(value).unwrap_err(),
                ParseError::InvalidNumber,
                "{value:?} accepted"
            );
        }
        for value in ["1", "50", "100", "500"] {
            assert!(parse_peer_list_limit(value).is_ok(), "{value:?} rejected");
        }
        for value in ["", "0", "501", "-1", "1.5", "99999999999999999999"] {
            assert_eq!(
                parse_peer_list_limit(value).unwrap_err(),
                ParseError::InvalidNumber,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn validates_host_lists() {
        for value in [
            "example.com",
            "a.example.com,b.example.com",
            "1.2.3.4:21117",
            "[::1]:21117",
        ] {
            assert!(parse_host_list(value).is_ok(), "{value:?} rejected");
        }
        for value in ["", "a,,b", ",a", "a b", "a,b;c"] {
            assert_eq!(
                parse_host_list(value).unwrap_err(),
                ParseError::InvalidHostList,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn validates_ip_lists() {
        for value in ["1.2.3.4", "1.2.3.4|::1"] {
            assert!(parse_ip_list(value).is_ok(), "{value:?} rejected");
        }
        for value in [
            "",
            "1.2.3.4|",
            "|1.2.3.4",
            "1.2.3.4||::1",
            "1.2.3.4 -",
            "all",
        ] {
            assert_eq!(
                parse_ip_list(value).unwrap_err(),
                ParseError::InvalidIp,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn parses_id_commands() {
        assert_eq!(parse_id_command("h").unwrap(), IdCommand::Help);
        assert_eq!(
            parse_id_command("rs a.example.com,b.example.com").unwrap(),
            IdCommand::RelayServers(Some("a.example.com,b.example.com"))
        );
        assert_eq!(
            parse_id_command("relay-servers").unwrap(),
            IdCommand::RelayServers(None)
        );
        assert_eq!(
            parse_id_command("ib").unwrap(),
            IdCommand::IpBlocker(IpBlockerCommand::List(0))
        );
        assert_eq!(
            parse_id_command("ib 5").unwrap(),
            IdCommand::IpBlocker(IpBlockerCommand::List(5))
        );
        assert_eq!(
            parse_id_command("ib 1.2.3.4").unwrap(),
            IdCommand::IpBlocker(IpBlockerCommand::Ip("1.2.3.4", false))
        );
        assert_eq!(
            parse_id_command("ib 1.2.3.4 -").unwrap(),
            IdCommand::IpBlocker(IpBlockerCommand::Ip("1.2.3.4", true))
        );
        assert_eq!(
            parse_id_command("ic 123456789").unwrap(),
            IdCommand::IpChanges(IpChangesCommand::Peer("123456789", false))
        );
        assert_eq!(
            parse_id_command("ic 5").unwrap(),
            IdCommand::IpChanges(IpChangesCommand::List(5))
        );
        assert_eq!(
            parse_id_command("tg 1.2.3.4").unwrap(),
            IdCommand::TestGeo("1.2.3.4".parse().unwrap(), None)
        );
        assert_eq!(
            parse_id_command("test-geo ::1 2001:db8::1").unwrap(),
            IdCommand::TestGeo("::1".parse().unwrap(), Some("2001:db8::1".parse().unwrap()))
        );
        assert_eq!(
            parse_id_command("aur y").unwrap(),
            IdCommand::AlwaysUseRelay(Some(true))
        );
        assert_eq!(parse_id_command("ml").unwrap(), IdCommand::MustLogin(None));
        assert_eq!(
            parse_id_command("peer-counts").unwrap(),
            IdCommand::PeerCounts
        );
        assert_eq!(
            parse_id_command("peer-get id 123456789").unwrap(),
            IdCommand::PeerGet(PeerGetCommand::Id("123456789"))
        );
        assert_eq!(
            parse_id_command("peer-get guid 0123456789abcdef0123456789abcdef").unwrap(),
            IdCommand::PeerGet(PeerGetCommand::Guid([
                0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab,
                0xcd, 0xef,
            ]))
        );
        assert_eq!(
            parse_id_command("peer-list 10 50").unwrap(),
            IdCommand::PeerList(PeerListCommand {
                offset: 10,
                limit: 50
            })
        );
        assert_eq!(
            parse_id_command("peer-list 1000000000 500").unwrap(),
            IdCommand::PeerList(PeerListCommand {
                offset: 1_000_000_000,
                limit: 500
            })
        );
        // peer-list-lean shares the peer-list window grammar.
        assert_eq!(
            parse_id_command("peer-list-lean 10 50").unwrap(),
            IdCommand::PeerListLean(PeerListCommand {
                offset: 10,
                limit: 50
            })
        );
        assert_eq!(parse_id_command("metrics").unwrap(), IdCommand::Metrics);
        assert_eq!(parse_id_command("limits").unwrap(), IdCommand::Limits);
        assert_eq!(parse_id_command("l").unwrap(), IdCommand::Limits);
        assert_eq!(
            parse_id_command("peer-status 0123456789abcdef0123456789abcdef 1").unwrap(),
            IdCommand::PeerStatus {
                guid: [
                    0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89,
                    0xab, 0xcd, 0xef,
                ],
                disabled: true,
            }
        );
        assert_eq!(
            parse_id_command("peer-status 0123456789ABCDEF0123456789ABCDEF 0").unwrap(),
            IdCommand::PeerStatus {
                guid: [
                    0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89,
                    0xab, 0xcd, 0xef,
                ],
                disabled: false,
            }
        );
        assert_eq!(
            parse_id_command("peer-delete 0123456789abcdef0123456789abcdef").unwrap(),
            IdCommand::PeerDelete([
                0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab,
                0xcd, 0xef,
            ])
        );
    }

    #[test]
    fn rejects_malformed_id_commands() {
        for line in [
            "",
            "h x",
            "peer-counts x",
            "peer-get",
            "peer-get id",
            "peer-get guid",
            "peer-get id 123456789 extra",
            "peer-get foo 123456789",
            "peer-get ID 123456789",
            "peer-get id 123/456",
            "peer-get id 123456789;drop",
            "peer-get id 123456789' OR '1'='1",
            "peer-get guid 0123456789abcdef0123456789abcde",
            "peer-get guid 0123456789abcdef0123456789abcdef0",
            "peer-get guid 0123456789abcdef0123456789abcdeg",
            "peer-get guid 0123456789abcdef 0123456789abcdef",
            "peer-list",
            "peer-list 0",
            "peer-list 0 0",
            "peer-list 0 501",
            "peer-list -1 10",
            "peer-list +1 10",
            "peer-list 1.5 10",
            "peer-list 1000000001 10",
            "peer-list 0 10 extra",
            "peer-list 0 10;drop",
            "peer-list 0 10' OR '1'='1",
            "peer-list-lean",
            "peer-list-lean 0",
            "peer-list-lean 0 0",
            "peer-list-lean 0 501",
            "peer-list-lean 0 10 extra",
            "metrics x",
            "limits x",
            "peer-status",
            "peer-status 0123456789abcdef0123456789abcdef",
            "peer-status 0123456789abcdef0123456789abcdef 2",
            "peer-status 0123456789abcdef0123456789abcdef -1",
            "peer-status 0123456789abcdef0123456789abcdef y",
            "peer-status 0123456789abcdef0123456789abcdef 1 extra",
            "peer-status 0123456789abcdef0123456789abcde 1",
            "peer-status 0123456789abcdef0123456789abcdeg 1",
            "peer-status 0123456789abcdef 0123456789abcdef 1",
            "peer-delete",
            "peer-delete 0123456789abcdef0123456789abcdef extra",
            "peer-delete 0123456789abcdef0123456789abcde",
            "peer-delete 0123456789abcdef0123456789abcdeg",
            "peer-delete 0123456789abcdef 0123456789abcdef",
            "rs a b",
            "rs a,,b",
            "ib -",
            "ib 1.2.3.4 - extra",
            "ib 1.2.3.4 h",
            "ib 10000001",
            "ic a b",
            "ic a/b",
            "aur maybe",
            "aur Y N",
            "ml 1",
            "tg",
            "tg 1.2.3.4 nope",
            "tg 1.2.3.4 ::1 extra",
            "unknown",
            "unknown a b",
            "ib  1.2.3.4",
            "ib\t1.2.3.4",
        ] {
            assert!(parse_id_command(line).is_err(), "{line:?} accepted");
        }
        let long_id = format!("peer-get id {}", "a".repeat(MAX_PEER_ID_BYTES + 1));
        assert_eq!(
            parse_id_command(&long_id).unwrap_err(),
            ParseError::InvalidPeerId
        );
    }

    #[test]
    fn parses_peer_deploy_receipt_command_strictly() {
        let guid = [
            0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab,
            0xcd, 0xef,
        ];
        for line in [
            "peer-deploy-receipt 1 0123456789abcdef0123456789abcdef",
            "peer-deploy-receipt 1 0123456789ABCDEF0123456789ABCDEF",
        ] {
            assert_eq!(
                parse_id_command(line).unwrap(),
                IdCommand::PeerDeployReceipt(guid),
                "{line:?}"
            );
        }
        for line in [
            "peer-deploy-receipt",
            "peer-deploy-receipt 1",
            "peer-deploy-receipt 2 0123456789abcdef0123456789abcdef",
            "peer-deploy-receipt 01 0123456789abcdef0123456789abcdef",
            "peer-deploy-receipt 1 0123456789abcdef0123456789abcde",
            "peer-deploy-receipt 1 0123456789abcdef0123456789abcdef0",
            "peer-deploy-receipt 1 0123456789abcdef0123456789abcdeg",
            "peer-deploy-receipt 1 0123456789abcdef 0123456789abcdef",
            "peer-deploy-receipt 1 0123456789abcdef0123456789abcdef extra",
            "peer-deploy-receipt 1  0123456789abcdef0123456789abcdef",
            "peer-deploy-receipt\t1 0123456789abcdef0123456789abcdef",
        ] {
            assert!(parse_id_command(line).is_err(), "{line:?} accepted");
        }
    }

    #[test]
    fn validates_relay_uuids_and_subject_ids() {
        for value in [
            "a",
            "relay-uuid",
            "0123456789abcdef",
            &"x".repeat(MAX_RELAY_UUID_BYTES),
        ] {
            assert!(parse_relay_uuid(value).is_ok(), "{value:?} rejected");
        }
        for value in ["", "a b", "a\tb", "a\nb", "\u{7f}", "é"] {
            assert_eq!(
                parse_relay_uuid(value).unwrap_err(),
                ParseError::InvalidArgument,
                "{value:?} accepted"
            );
        }
        let long = "x".repeat(MAX_RELAY_UUID_BYTES + 1);
        assert_eq!(
            parse_relay_uuid(&long).unwrap_err(),
            ParseError::InvalidArgument
        );

        for value in ["0", "7", "4294967295"] {
            assert!(parse_subject_id(value).is_ok(), "{value:?} rejected");
        }
        for value in ["", "-1", "+1", "1.5", "4294967296", "99999999999999999999"] {
            assert_eq!(
                parse_subject_id(value).unwrap_err(),
                ParseError::InvalidNumber,
                "{value:?} accepted"
            );
        }
    }

    #[test]
    fn parses_relay_commands() {
        assert_eq!(parse_relay_command("h").unwrap(), RelayCommand::Help);
        assert_eq!(parse_relay_command("u").unwrap(), RelayCommand::Usage);
        assert_eq!(
            parse_relay_command("metrics").unwrap(),
            RelayCommand::Metrics
        );
        assert_eq!(parse_relay_command("limits").unwrap(), RelayCommand::Limits);
        assert_eq!(parse_relay_command("l").unwrap(), RelayCommand::Limits);
        assert_eq!(
            parse_relay_command("ba 1.2.3.4|::1").unwrap(),
            RelayCommand::BlacklistAdd(Some("1.2.3.4|::1"))
        );
        assert_eq!(
            parse_relay_command("blacklist-remove all").unwrap(),
            RelayCommand::BlacklistRemove(Some("all"))
        );
        assert_eq!(
            parse_relay_command("Br").unwrap(),
            RelayCommand::BlocklistRemove(None)
        );
        assert_eq!(
            parse_relay_command("blacklist").unwrap(),
            RelayCommand::Blacklist(None)
        );
        assert_eq!(
            parse_relay_command("b 1.2.3.4").unwrap(),
            RelayCommand::Blacklist(Some("1.2.3.4"))
        );
        assert_eq!(
            parse_relay_command("dt 1.5").unwrap(),
            RelayCommand::DowngradeThreshold(Some(1.5))
        );
        assert_eq!(
            parse_relay_command("t 10").unwrap(),
            RelayCommand::DowngradeStartCheck(Some(10))
        );
        assert_eq!(
            parse_relay_command("tb").unwrap(),
            RelayCommand::TotalBandwidth(None)
        );
        assert_eq!(
            parse_relay_command("ls 100").unwrap(),
            RelayCommand::LimitSpeed(Some(100.0))
        );
        assert_eq!(
            parse_relay_command(
                "relay-grant relay-uuid 0123456789abcdef0123456789abcdef 4294967295"
            )
            .unwrap(),
            RelayCommand::RelayGrant {
                uuid: "relay-uuid",
                target_guid: [
                    0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89,
                    0xab, 0xcd, 0xef,
                ],
                subject_id: u32::MAX,
                commercial: None,
            }
        );
    }

    // The accepted and rejected extended lines are the shared cross-language
    // fixture: the Go grammar mirror tests in api/service/server_cmd_grammar_test.go
    // use the same values, so the daemon and the API mirror cannot drift apart.
    #[test]
    fn parses_extended_relay_grants() {
        let guid = "0123456789abcdef0123456789abcdef";
        let target = parse_peer_guid(guid).unwrap();
        assert_eq!(
            parse_relay_command(&format!("relay-grant u1 {guid} 7 free user:42 1 5120")).unwrap(),
            RelayCommand::RelayGrant {
                uuid: "u1",
                target_guid: target,
                subject_id: 7,
                commercial: Some(RelayGrantContext {
                    class: RelayGrantClass::Free,
                    scope: Some("user:42".to_owned()),
                    channels: Some(1),
                    bandwidth_kbps: Some(5120),
                }),
            }
        );
        assert_eq!(
            parse_relay_command(&format!(
                "relay-grant u2 {guid} 0 pro license:0123456789abcdef 1000000 1000000000"
            ))
            .unwrap(),
            RelayCommand::RelayGrant {
                uuid: "u2",
                target_guid: target,
                subject_id: 0,
                commercial: Some(RelayGrantContext {
                    class: RelayGrantClass::Pro,
                    scope: Some("license:0123456789abcdef".to_owned()),
                    channels: Some(MAX_RELAY_CHANNELS),
                    bandwidth_kbps: Some(MAX_RELAY_BANDWIDTH_KBPS),
                }),
            }
        );
        // The anonymous pool has no scope and no grant-supplied channel cap.
        assert_eq!(
            parse_relay_command(&format!("relay-grant u3 {guid} 3 free - - 5120")).unwrap(),
            RelayCommand::RelayGrant {
                uuid: "u3",
                target_guid: target,
                subject_id: 3,
                commercial: Some(RelayGrantContext {
                    class: RelayGrantClass::Free,
                    scope: None,
                    channels: None,
                    bandwidth_kbps: Some(5120),
                }),
            }
        );
    }

    #[test]
    fn rejects_malformed_extended_relay_grants() {
        let guid = "0123456789abcdef0123456789abcdef";
        for line in [
            // Between the legacy and the complete form.
            format!("relay-grant u {guid} 1 free"),
            format!("relay-grant u {guid} 1 free user:1"),
            format!("relay-grant u {guid} 1 free user:1 2"),
            // Unknown class, malformed scope, zero/oversized caps.
            format!("relay-grant u {guid} 1 premium user:1 2 3"),
            format!("relay-grant u {guid} 1 free user:1;drop 2 3"),
            format!(
                "relay-grant u {guid} 1 free {} 2 3",
                "a".repeat(MAX_RELAY_SCOPE_BYTES + 1)
            ),
            format!("relay-grant u {guid} 1 free user:1 0 3"),
            format!("relay-grant u {guid} 1 free user:1 1000001 3"),
            format!("relay-grant u {guid} 1 free user:1 2 0"),
            format!("relay-grant u {guid} 1 free user:1 2 1000000001"),
            // Pro without a scope, and an anonymous grant with a cap.
            format!("relay-grant u {guid} 1 pro - 2 3"),
            format!("relay-grant u {guid} 1 free - 2 3"),
        ] {
            assert!(parse_relay_command(&line).is_err(), "{line:?} accepted");
        }
    }

    #[test]
    fn rejects_malformed_relay_commands() {
        for line in [
            "",
            "h x",
            "u x",
            "metrics x",
            "limits x",
            "ba 1.2.3.4 -",
            "ba 1.2.3.4|",
            "ba all",
            "br all|1.2.3.4",
            "b 1.2.3.4 -",
            "b all",
            "B 1.2.3.4 extra",
            "dt -1",
            "dt NaN",
            "t 10.5",
            "t 1000001",
            "ls 1e3",
            "sb 1000000.5",
            "unknown a b",
            "ba  1.2.3.4",
            "relay-grant",
            "relay-grant relay-uuid 0123456789abcdef0123456789abcdef",
            "relay-grant relay-uuid 0123456789abcdef0123456789abcdef 1 extra",
            "relay-grant relay-uuid 0123456789abcdef0123456789abcde 1",
            "relay-grant relay-uuid 0123456789abcdef0123456789abcdef -1",
            "relay-grant relay-uuid 0123456789abcdef0123456789abcdef 1.5",
            "relay-grant relay-uuid 0123456789abcdef0123456789abcdef 4294967296",
            "relay-grant relay uuid 0123456789abcdef0123456789abcdef 1",
            "relay-grant relay-uuid\t0123456789abcdef0123456789abcdef 1",
            "relay-grant relay-uuid 0123456789abcdef0123456789abcdef 1\nblacklist-add all",
        ] {
            assert!(parse_relay_command(line).is_err(), "{line:?} accepted");
        }
    }
}
