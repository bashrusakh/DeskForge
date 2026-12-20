//! Minimal STUN Binding responder (RFC 8489, which obsoletes RFC 5389).
//!
//! Only Binding requests are answered. There is deliberately no
//! MAPPED-ADDRESS (RFC 3489) fallback, no SOFTWARE attribute (no version
//! disclosure), and no FINGERPRINT or MESSAGE-INTEGRITY authentication or
//! echo. A valid request produces at most one response, which bounds
//! amplification. The codec here is pure; the caller owns the socket I/O.

use hbb_common::{bail, ResultType};
use std::net::{IpAddr, SocketAddr};

/// Fixed magic cookie (RFC 8489 section 5).
const MAGIC_COOKIE: u32 = 0x2112_A442;
const HEADER_LEN: usize = 20;

// Message types (RFC 8489 section 5): Binding method, request and response
// classes.
const BINDING_REQUEST: u16 = 0x0001;
const BINDING_SUCCESS_RESPONSE: u16 = 0x0101;
const BINDING_ERROR_RESPONSE: u16 = 0x0111;

// Attribute types from the IANA STUN Attributes registry (RFC 8489
// sections 14 and 18.3, RFC 8445 for the ICE attributes).
const ATTR_MAPPED_ADDRESS: u16 = 0x0001;
const ATTR_USERNAME: u16 = 0x0006;
const ATTR_PASSWORD: u16 = 0x0007;
const ATTR_MESSAGE_INTEGRITY: u16 = 0x0008;
const ATTR_ERROR_CODE: u16 = 0x0009;
const ATTR_UNKNOWN_ATTRIBUTES: u16 = 0x000A;
const ATTR_REALM: u16 = 0x0014;
const ATTR_NONCE: u16 = 0x0015;
const ATTR_MESSAGE_INTEGRITY_SHA256: u16 = 0x001C;
const ATTR_USERHASH: u16 = 0x001E;
const ATTR_XOR_MAPPED_ADDRESS: u16 = 0x0020;
const ATTR_PRIORITY: u16 = 0x0024;
const ATTR_USE_CANDIDATE: u16 = 0x0025;
const ATTR_FINGERPRINT: u16 = 0x8028;

/// Parses the `STUN` setting: unset/empty and `N` disable it, only `Y`
/// enables it. Invalid values are rejected instead of silently disabling.
pub fn parse_enabled(value: &str) -> ResultType<bool> {
    match value.trim().to_ascii_uppercase().as_str() {
        "" | "N" => Ok(false),
        "Y" => Ok(true),
        other => bail!("STUN must be Y/N, got {other:?}"),
    }
}

/// Attributes this responder understands, so they are ignored rather than
/// rejected. Anything else below 0x8000 is comprehension-required and gets a
/// 420 error response (RFC 8489 section 6.3.1). The ICE attributes are
/// recognized so connectivity checks are answered instead of rejected.
fn understood(attr_type: u16) -> bool {
    matches!(
        attr_type,
        ATTR_MAPPED_ADDRESS
            | ATTR_USERNAME
            | ATTR_PASSWORD
            | ATTR_MESSAGE_INTEGRITY
            | ATTR_ERROR_CODE
            | ATTR_UNKNOWN_ATTRIBUTES
            | ATTR_REALM
            | ATTR_NONCE
            | ATTR_MESSAGE_INTEGRITY_SHA256
            | ATTR_USERHASH
            | ATTR_XOR_MAPPED_ADDRESS
            | ATTR_PRIORITY
            | ATTR_USE_CANDIDATE
    )
}

/// Builds the reply for one datagram, or `None` when it is not a valid
/// Binding request and must be silently ignored: RFC 8489 section 6.3.1
/// never answers basic-check failures with an error.
pub fn binding_response(datagram: &[u8], peer: SocketAddr) -> Option<Vec<u8>> {
    if datagram.len() < HEADER_LEN {
        return None;
    }
    // The two most significant bits of every STUN message are zero; this
    // distinguishes STUN from other protocols multiplexed on the port
    // (RFC 8489 section 5).
    if datagram[0] & 0xC0 != 0 {
        return None;
    }
    let msg_type = u16::from_be_bytes([datagram[0], datagram[1]]);
    // Indications and response classes get no reply.
    if msg_type != BINDING_REQUEST {
        return None;
    }
    if u32::from_be_bytes([datagram[4], datagram[5], datagram[6], datagram[7]]) != MAGIC_COOKIE {
        return None;
    }
    let msg_len = u16::from_be_bytes([datagram[2], datagram[3]]) as usize;
    // Attributes are 32-bit aligned and the length covers exactly the rest
    // of the datagram (RFC 8489 section 5).
    if msg_len % 4 != 0 || msg_len != datagram.len() - HEADER_LEN {
        return None;
    }
    let txid: [u8; 12] = datagram[8..20].try_into().ok()?;
    let unknown = unknown_required_attributes(&datagram[HEADER_LEN..])?;
    if unknown.is_empty() {
        Some(binding_success(&txid, peer))
    } else {
        Some(binding_error(&txid, &unknown))
    }
}

/// Walks the attribute area and returns the unknown comprehension-required
/// types. `None` means a truncated header or value.
fn unknown_required_attributes(mut attributes: &[u8]) -> Option<Vec<u16>> {
    let mut unknown = Vec::new();
    let mut after_message_integrity = false;
    while !attributes.is_empty() {
        if attributes.len() < 4 {
            return None;
        }
        let attr_type = u16::from_be_bytes([attributes[0], attributes[1]]);
        let attr_len = u16::from_be_bytes([attributes[2], attributes[3]]) as usize;
        // Values are padded to a 32-bit boundary (RFC 8489 section 14).
        let padded_len = (attr_len + 3) & !3;
        if attributes.len() < 4 + padded_len {
            return None;
        }
        // RFC 8489 section 9: attributes after MESSAGE-INTEGRITY are
        // ignored, except MESSAGE-INTEGRITY-SHA256 and FINGERPRINT.
        let visible = !after_message_integrity
            || matches!(attr_type, ATTR_MESSAGE_INTEGRITY_SHA256 | ATTR_FINGERPRINT);
        if visible && attr_type < 0x8000 && !understood(attr_type) {
            unknown.push(attr_type);
        }
        if attr_type == ATTR_MESSAGE_INTEGRITY {
            after_message_integrity = true;
        }
        attributes = &attributes[4 + padded_len..];
    }
    Some(unknown)
}

/// Binding Success Response with XOR-MAPPED-ADDRESS (RFC 8489 sections
/// 6.3.1.1 and 14.2).
fn binding_success(txid: &[u8; 12], peer: SocketAddr) -> Vec<u8> {
    let mut body = Vec::new();
    push_attribute(
        &mut body,
        ATTR_XOR_MAPPED_ADDRESS,
        &xor_mapped_address(txid, peer),
    );
    message(BINDING_SUCCESS_RESPONSE, txid, &body)
}

/// Binding Error Response with ERROR-CODE 420 and UNKNOWN-ATTRIBUTES
/// (RFC 8489 sections 6.3.1, 14.8 and 14.13).
fn binding_error(txid: &[u8; 12], unknown: &[u16]) -> Vec<u8> {
    const REASON: &str = "Unknown Attribute";
    let mut body = Vec::new();
    let mut error_code = vec![0, 0, 4, 20]; // reserved, class 4, number 20
    error_code.extend_from_slice(REASON.as_bytes());
    push_attribute(&mut body, ATTR_ERROR_CODE, &error_code);
    let mut unknown_attributes = Vec::with_capacity(unknown.len() * 2);
    for attr_type in unknown {
        unknown_attributes.extend_from_slice(&attr_type.to_be_bytes());
    }
    push_attribute(&mut body, ATTR_UNKNOWN_ATTRIBUTES, &unknown_attributes);
    message(BINDING_ERROR_RESPONSE, txid, &body)
}

/// XOR-MAPPED-ADDRESS value (RFC 8489 section 14.2). A dual-stack listener
/// reports IPv4 peers as IPv4-mapped IPv6 addresses; those are answered as
/// native IPv4.
fn xor_mapped_address(txid: &[u8; 12], peer: SocketAddr) -> Vec<u8> {
    let ip = match peer.ip() {
        IpAddr::V6(v6) => v6.to_ipv4_mapped().map_or(IpAddr::V6(v6), IpAddr::V4),
        ip => ip,
    };
    let cookie = MAGIC_COOKIE.to_be_bytes();
    let xor_port = peer.port() ^ u16::from_be_bytes([cookie[0], cookie[1]]);
    let (family, xor_addr) = match ip {
        IpAddr::V4(v4) => {
            let mut addr = v4.octets();
            for (byte, cookie) in addr.iter_mut().zip(cookie) {
                *byte ^= cookie;
            }
            (0x01, addr.to_vec())
        }
        IpAddr::V6(v6) => {
            // IPv6 is XORed with the magic cookie followed by the
            // transaction ID.
            let mut mask = [0u8; 16];
            mask[..4].copy_from_slice(&cookie);
            mask[4..].copy_from_slice(txid);
            let mut addr = v6.octets();
            for (byte, mask) in addr.iter_mut().zip(mask) {
                *byte ^= mask;
            }
            (0x02, addr.to_vec())
        }
    };
    let mut value = Vec::with_capacity(4 + xor_addr.len());
    value.push(0); // first 8 bits are reserved
    value.push(family);
    value.extend_from_slice(&xor_port.to_be_bytes());
    value.extend_from_slice(&xor_addr);
    value
}

fn message(msg_type: u16, txid: &[u8; 12], body: &[u8]) -> Vec<u8> {
    let mut out = Vec::with_capacity(HEADER_LEN + body.len());
    out.extend_from_slice(&msg_type.to_be_bytes());
    // Responses here are tiny, far below the u16 message-length field.
    out.extend_from_slice(&(body.len() as u16).to_be_bytes());
    out.extend_from_slice(&MAGIC_COOKIE.to_be_bytes());
    out.extend_from_slice(txid);
    out.extend_from_slice(body);
    out
}

fn push_attribute(out: &mut Vec<u8>, attr_type: u16, value: &[u8]) {
    out.extend_from_slice(&attr_type.to_be_bytes());
    out.extend_from_slice(&(value.len() as u16).to_be_bytes());
    out.extend_from_slice(value);
    // Pad the value to a 32-bit boundary with zero bytes (RFC 8489
    // section 14).
    out.resize(out.len() + (4 - value.len() % 4) % 4, 0);
}

#[cfg(test)]
mod tests {
    use super::*;
    use hbb_common::{
        protobuf::Message as _,
        rendezvous_proto::{RegisterPeer, RendezvousMessage},
    };
    use std::net::{Ipv4Addr, Ipv6Addr};

    const TXID: [u8; 12] = [0xA1; 12];

    fn request(msg_type: u16, txid: &[u8; 12], attributes: &[u8]) -> Vec<u8> {
        let mut out = Vec::new();
        out.extend_from_slice(&msg_type.to_be_bytes());
        out.extend_from_slice(&(attributes.len() as u16).to_be_bytes());
        out.extend_from_slice(&MAGIC_COOKIE.to_be_bytes());
        out.extend_from_slice(txid);
        out.extend_from_slice(attributes);
        out
    }

    fn attribute(attr_type: u16, value: &[u8]) -> Vec<u8> {
        let mut out = Vec::new();
        out.extend_from_slice(&attr_type.to_be_bytes());
        out.extend_from_slice(&(value.len() as u16).to_be_bytes());
        out.extend_from_slice(value);
        out.resize(out.len() + (4 - value.len() % 4) % 4, 0);
        out
    }

    fn attributes(response: &[u8]) -> Vec<(u16, Vec<u8>)> {
        let mut rest = &response[HEADER_LEN..];
        let mut decoded = Vec::new();
        while !rest.is_empty() {
            let attr_type = u16::from_be_bytes([rest[0], rest[1]]);
            let len = u16::from_be_bytes([rest[2], rest[3]]) as usize;
            decoded.push((attr_type, rest[4..4 + len].to_vec()));
            rest = &rest[4 + ((len + 3) & !3)..];
        }
        decoded
    }

    /// Decodes XOR-MAPPED-ADDRESS for the fixed test transaction ID.
    fn xor_address(response: &[u8]) -> SocketAddr {
        let (_, value) = attributes(response)
            .into_iter()
            .find(|(attr_type, _)| *attr_type == ATTR_XOR_MAPPED_ADDRESS)
            .expect("response has no XOR-MAPPED-ADDRESS");
        let port = u16::from_be_bytes([value[2], value[3]]) ^ 0x2112;
        let ip = match value[1] {
            0x01 => IpAddr::V4(Ipv4Addr::new(
                value[4] ^ 0x21,
                value[5] ^ 0x12,
                value[6] ^ 0xA4,
                value[7] ^ 0x42,
            )),
            0x02 => {
                let mut mask = [0u8; 16];
                mask[..4].copy_from_slice(&MAGIC_COOKIE.to_be_bytes());
                mask[4..].copy_from_slice(&TXID);
                let mut addr = [0u8; 16];
                for (i, byte) in addr.iter_mut().enumerate() {
                    *byte = value[4 + i] ^ mask[i];
                }
                IpAddr::V6(Ipv6Addr::from(addr))
            }
            family => panic!("unexpected address family {family}"),
        };
        SocketAddr::new(ip, port)
    }

    #[test]
    fn ipv4_binding_success_has_exact_layout() {
        let peer: SocketAddr = "192.0.2.1:32853".parse().unwrap();
        let response = binding_response(&request(BINDING_REQUEST, &TXID, &[]), peer).unwrap();
        assert_eq!(response.len(), 32);
        assert_eq!(&response[..2], &[0x01, 0x01]);
        assert_eq!(&response[2..4], &12u16.to_be_bytes());
        assert_eq!(&response[4..8], &MAGIC_COOKIE.to_be_bytes());
        assert_eq!(&response[8..20], &TXID);
        assert_eq!(&response[20..22], &ATTR_XOR_MAPPED_ADDRESS.to_be_bytes());
        assert_eq!(&response[22..24], &8u16.to_be_bytes());
        assert_eq!(response[24], 0);
        assert_eq!(response[25], 1);
        assert_eq!(xor_address(&response), peer);
    }

    #[test]
    fn ipv6_binding_success_uses_the_transaction_id_in_the_xor() {
        let peer: SocketAddr = "[2001:db8::1]:3478".parse().unwrap();
        let response = binding_response(&request(BINDING_REQUEST, &TXID, &[]), peer).unwrap();
        assert_eq!(response.len(), 44);
        assert_eq!(&response[2..4], &24u16.to_be_bytes());
        let decoded = attributes(&response);
        assert_eq!(decoded.len(), 1);
        assert_eq!(decoded[0].0, ATTR_XOR_MAPPED_ADDRESS);
        assert_eq!(decoded[0].1.len(), 20);
        assert_eq!(decoded[0].1[1], 2);
        assert_eq!(xor_address(&response), peer);
        // The IPv6 mask includes the transaction ID, so another ID changes
        // the encoded address bytes.
        let mut other_txid = TXID;
        other_txid[0] ^= 0xFF;
        let other = binding_response(&request(BINDING_REQUEST, &other_txid, &[]), peer).unwrap();
        assert_ne!(other[28..44], response[28..44]);
    }

    #[test]
    fn ipv4_mapped_ipv6_peer_is_answered_as_ipv4() {
        let peer: SocketAddr = "[::ffff:192.0.2.1]:1234".parse().unwrap();
        let response = binding_response(&request(BINDING_REQUEST, &TXID, &[]), peer).unwrap();
        assert_eq!(response.len(), 32);
        let decoded = attributes(&response);
        assert_eq!(decoded[0].1[1], 1);
        assert_eq!(xor_address(&response), "192.0.2.1:1234".parse().unwrap());
    }

    #[test]
    fn unknown_comprehension_required_attributes_get_420() {
        let attrs = [attribute(0x0002, &[]), attribute(0x0003, &[0; 4])].concat();
        let peer: SocketAddr = "192.0.2.1:1".parse().unwrap();
        let response = binding_response(&request(BINDING_REQUEST, &TXID, &attrs), peer).unwrap();
        assert_eq!(&response[..2], &[0x01, 0x11]);
        assert_eq!(&response[4..8], &MAGIC_COOKIE.to_be_bytes());
        assert_eq!(&response[8..20], &TXID);
        assert_eq!(u16::from_be_bytes([response[2], response[3]]), 36);
        let decoded = attributes(&response);
        assert_eq!(decoded.len(), 2);
        assert_eq!(decoded[0].0, ATTR_ERROR_CODE);
        assert_eq!(&decoded[0].1[..4], &[0, 0, 4, 20]);
        assert_eq!(&decoded[0].1[4..], b"Unknown Attribute");
        assert_eq!(decoded[1].0, ATTR_UNKNOWN_ATTRIBUTES);
        assert_eq!(decoded[1].1, [0, 2, 0, 3]);
    }

    #[test]
    fn ice_and_optional_attributes_are_ignored() {
        let attributes = [
            attribute(ATTR_PRIORITY, &[0; 4]),
            attribute(ATTR_USE_CANDIDATE, &[]),
            attribute(0x8022, b"agent"),
        ]
        .concat();
        let peer: SocketAddr = "192.0.2.1:9".parse().unwrap();
        let response =
            binding_response(&request(BINDING_REQUEST, &TXID, &attributes), peer).unwrap();
        assert_eq!(&response[..2], &[0x01, 0x01]);
        assert_eq!(xor_address(&response), peer);
    }

    #[test]
    fn ice_credentials_are_understood_not_420() {
        // RFC 8445 section 7.1.2: connectivity checks carry USERNAME and
        // PASSWORD (ICE credentials) before MESSAGE-INTEGRITY and PRIORITY.
        let attributes = [
            attribute(ATTR_USERNAME, b"ufrag"),
            attribute(ATTR_PASSWORD, b"pwd"),
            attribute(ATTR_MESSAGE_INTEGRITY, &[0; 20]),
            attribute(ATTR_PRIORITY, &[0; 4]),
        ]
        .concat();
        let peer: SocketAddr = "192.0.2.1:9".parse().unwrap();
        let response =
            binding_response(&request(BINDING_REQUEST, &TXID, &attributes), peer).unwrap();
        assert_eq!(&response[..2], &[0x01, 0x01]);
        assert_eq!(xor_address(&response), peer);
    }

    #[test]
    fn unknown_attributes_after_message_integrity_are_ignored() {
        let attributes = [
            attribute(ATTR_MESSAGE_INTEGRITY, &[0; 20]),
            attribute(0x0002, &[]),
        ]
        .concat();
        let peer: SocketAddr = "192.0.2.1:9".parse().unwrap();
        let response =
            binding_response(&request(BINDING_REQUEST, &TXID, &attributes), peer).unwrap();
        assert_eq!(&response[..2], &[0x01, 0x01]);
    }

    #[test]
    fn malformed_and_non_binding_datagrams_are_ignored() {
        let peer: SocketAddr = "192.0.2.1:1".parse().unwrap();
        let valid = request(BINDING_REQUEST, &TXID, &[]);
        let mut wrong_cookie = valid.clone();
        wrong_cookie[4] ^= 0xFF;
        let mut longer_than_declared = valid.clone();
        longer_than_declared.push(0);
        let mut protobuf = RendezvousMessage::new();
        protobuf.set_register_peer(RegisterPeer {
            id: "x".repeat(32),
            ..Default::default()
        });
        let cases = [
            ("empty", Vec::new()),
            ("short", valid[..19].to_vec()),
            ("wrong cookie", wrong_cookie),
            ("length mismatch", longer_than_declared),
            (
                "length not 32-bit aligned",
                request(BINDING_REQUEST, &TXID, &[0; 2]),
            ),
            (
                "truncated attribute",
                request(
                    BINDING_REQUEST,
                    &TXID,
                    &[0x00, 0x02, 0x00, 0x08, 0, 0, 0, 0],
                ),
            ),
            ("binding indication", request(0x0011, &TXID, &[])),
            ("binding success response", request(0x0101, &TXID, &[])),
            ("protobuf bytes", protobuf.write_to_bytes().unwrap()),
        ];
        for (name, datagram) in cases {
            assert!(
                binding_response(&datagram, peer).is_none(),
                "{name} was answered"
            );
        }
    }

    #[test]
    fn parse_enabled_parses_strictly() {
        for value in ["", "N", "n", " N "] {
            assert!(!parse_enabled(value).unwrap(), "accepted {value:?} as on");
        }
        for value in ["Y", "y", " Y "] {
            assert!(parse_enabled(value).unwrap(), "accepted {value:?} as off");
        }
        for invalid in ["maybe", "2", "true"] {
            let err = parse_enabled(invalid).unwrap_err().to_string();
            assert!(
                err.contains("STUN") && err.contains("Y/N"),
                "unclear error for {invalid:?}: {err}"
            );
        }
    }
}
