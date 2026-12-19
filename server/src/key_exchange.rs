//! Key exchange v1 offer and completion for the ID server.
//!
//! Adapted from rustdesk-server PR #734 (head 39b1b3f6). Local changes:
//! libsodium-rs instead of sodiumoxide, a per-connection offer, the advertised
//! version stored in the offer, and strict reply validation.

use hbb_common::{
    bail,
    bytes::Bytes,
    protobuf::Message as _,
    rendezvous_proto::{KeyExchange, KxParams},
    tcp::{kx_version_for, Encrypt, KxTranscript, KX_PARAMS_DOMAIN, KX_VERSION_LATEST},
    ResultType,
};
use libsodium_rs::{crypto_box as box_, crypto_sign as sign};

/// Bit 255 of an X25519 public key, the high bit of its last byte. X25519
/// masks it, so a marked key still computes the same shared secret, while the
/// server signature can cover the mark and distinguish v1 keys from legacy
/// ones.
const MARK_BYTE: usize = 31;
const MARK_MASK: u8 = 0x80;

/// Server-side state of one v1 offer, kept until its reply arrives.
pub(crate) struct Offer {
    sk: box_::SecretKey,
    /// The ephemeral public key as sent: marked, and bound into the transcript.
    pk: [u8; box_::PUBLICKEYBYTES],
    /// The version actually advertised, bound into the transcript.
    pub(crate) advertised: u32,
}

/// Build a fresh v1 offer: a per-connection box keypair, its public key
/// marked and signed, and the signed parameters beside it.
pub(crate) fn offer(server_sk: &sign::SecretKey) -> ResultType<(KeyExchange, Offer)> {
    let (eph_pk, eph_sk) = box_::KeyPair::generate().into_tuple();
    let mut marked = *eph_pk.as_bytes();
    marked[MARK_BYTE] |= MARK_MASK;
    let params = KxParams {
        pk: Bytes::copy_from_slice(&marked),
        version: KX_VERSION_LATEST,
        ..Default::default()
    };
    let mut signed = KX_PARAMS_DOMAIN.to_vec();
    signed.extend_from_slice(&params.write_to_bytes()?);
    let exchange = KeyExchange {
        keys: vec![Bytes::from(sign::sign(&marked, server_sk)?)],
        version: KX_VERSION_LATEST,
        signed_params: Bytes::from(sign::sign(&signed, server_sk)?),
        ..Default::default()
    };
    Ok((
        exchange,
        Offer {
            sk: eph_sk,
            pk: marked,
            advertised: KX_VERSION_LATEST,
        },
    ))
}

/// Complete a v1 exchange from the client's reply, as responder.
///
/// The version is validated before the sealed key is decoded, so a legacy or
/// inconsistent reply is refused with its version named rather than a generic
/// decryption failure.
pub(crate) fn complete(offer: &Offer, reply: &KeyExchange) -> ResultType<Encrypt> {
    if reply.keys.len() != 2 {
        bail!(
            "key exchange v1 reply must carry 2 keys, got {}",
            reply.keys.len()
        );
    }
    if reply.version == 0 {
        bail!("legacy key exchange v0 is refused; the client must support v1");
    }
    if reply.version > offer.advertised {
        bail!(
            "client picked key exchange version {} above the advertised {}",
            reply.version,
            offer.advertised
        );
    }
    // The client picks min(advertised, its own latest), so any version the
    // server can speak up to its latest is a consistent negotiation: both
    // sides derive the split keys from the picked value and the transcript.
    let supported = kx_version_for(offer.advertised);
    if reply.version > supported {
        bail!(
            "client picked key exchange version {} above the highest version this server supports {}",
            reply.version,
            supported
        );
    }
    let key = Encrypt::decode(&reply.keys[1], &reply.keys[0], &offer.sk)?;
    Encrypt::new_split(
        key,
        false,
        &KxTranscript {
            initiator_pk: &reply.keys[0],
            responder_pk: &offer.pk,
            advertised: offer.advertised,
            picked: reply.version,
        },
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use hbb_common::bytes::BytesMut;
    use libsodium_rs::crypto_secretbox;

    fn server_keypair() -> (sign::PublicKey, sign::SecretKey) {
        sign::KeyPair::generate().unwrap().into_tuple()
    }

    /// Verify an offer the way the merged client does: the signed marked key,
    /// then the signed parameters bound to it and to the advertised version.
    fn verify_offer(server_pk: &sign::PublicKey, ex: &KeyExchange) -> Vec<u8> {
        let marked = sign::verify(&ex.keys[0], server_pk).expect("keys[0] is signed");
        assert_eq!(marked.len(), box_::PUBLICKEYBYTES);
        let signed = sign::verify(&ex.signed_params, server_pk).expect("signed_params is signed");
        assert_eq!(&signed[..KX_PARAMS_DOMAIN.len()], KX_PARAMS_DOMAIN);
        let params = KxParams::parse_from_bytes(&signed[KX_PARAMS_DOMAIN.len()..]).unwrap();
        assert_eq!(params.pk.as_ref(), marked.as_slice());
        assert_eq!(params.version, ex.version);
        marked
    }

    /// The merged client's side of a v1 exchange: verify the offer, seal a
    /// fresh secretbox key to the marked server key, and pick the shared
    /// version. `advertised` is the version the client saw in the offer; tests
    /// simulating a wider advertised range pass it explicitly.
    fn client_accept_for(
        server_pk: &sign::PublicKey,
        ex: &KeyExchange,
        advertised: u32,
    ) -> (KeyExchange, Encrypt) {
        let marked = verify_offer(server_pk, ex);
        let picked = ex.version.min(KX_VERSION_LATEST);
        let (client_pk, client_sk) = box_::KeyPair::generate().into_tuple();
        let key = crypto_secretbox::Key::generate();
        let nonce = box_::Nonce::from_bytes_exact([0; box_::NONCEBYTES]);
        let sealed = box_::seal(
            key.as_bytes(),
            &nonce,
            &box_::PublicKey::from_bytes(&marked).unwrap(),
            &client_sk,
        )
        .unwrap();
        let reply = KeyExchange {
            keys: vec![
                Bytes::copy_from_slice(client_pk.as_bytes()),
                Bytes::from(sealed),
            ],
            version: picked,
            ..Default::default()
        };
        let client = Encrypt::new_split(
            key,
            true,
            &KxTranscript {
                initiator_pk: client_pk.as_bytes(),
                responder_pk: &marked,
                advertised,
                picked,
            },
        )
        .unwrap();
        (reply, client)
    }

    fn client_accept(server_pk: &sign::PublicKey, ex: &KeyExchange) -> (KeyExchange, Encrypt) {
        client_accept_for(server_pk, ex, ex.version)
    }

    fn assert_round_trip(mut server: Encrypt, mut client: Encrypt) {
        for message in [b"short".as_slice(), &[7u8; 4096]] {
            let sealed = server.enc(message);
            let mut buf = BytesMut::from(&sealed[..]);
            client.dec(&mut buf).unwrap();
            assert_eq!(&buf[..], message);

            let sealed = client.enc(message);
            let mut buf = BytesMut::from(&sealed[..]);
            server.dec(&mut buf).unwrap();
            assert_eq!(&buf[..], message);
        }
    }

    #[test]
    fn offer_is_marked_and_bound_to_its_signature() {
        let (server_pk, server_sk) = server_keypair();
        let (ex, _offer) = offer(&server_sk).unwrap();
        assert_eq!(ex.keys.len(), 1);
        assert_eq!(ex.version, KX_VERSION_LATEST);
        let marked = verify_offer(&server_pk, &ex);
        assert_eq!(marked[MARK_BYTE] & MARK_MASK, MARK_MASK);

        let mut tampered = ex.clone();
        let mut params = tampered.signed_params.to_vec();
        let last = params.len() - 1;
        params[last] ^= 1;
        tampered.signed_params = Bytes::from(params);
        assert!(sign::verify(&tampered.signed_params, &server_pk).is_none());

        let mut tampered = ex;
        let mut key = tampered.keys[0].to_vec();
        key[5] ^= 1;
        tampered.keys[0] = Bytes::from(key);
        assert!(sign::verify(&tampered.keys[0], &server_pk).is_none());
    }

    #[test]
    fn v1_round_trip_matches_the_merged_client() {
        let (server_pk, server_sk) = server_keypair();
        let (ex, state) = offer(&server_sk).unwrap();
        let (reply, client) = client_accept(&server_pk, &ex);
        let server = complete(&state, &reply).unwrap();
        assert_round_trip(server, client);

        // A server advertising a newer version than it implements: the client
        // picks its own latest, below the advertised version, and both sides
        // still derive the same split keys from the picked version.
        let (ex_wide, mut wide) = offer(&server_sk).unwrap();
        wide.advertised = KX_VERSION_LATEST + 1;
        let (reply, client) = client_accept_for(&server_pk, &ex_wide, wide.advertised);
        assert_eq!(reply.version, KX_VERSION_LATEST);
        let server = complete(&wide, &reply).unwrap();
        assert_round_trip(server, client);
    }

    #[test]
    fn offers_are_unique_and_replies_bind_to_one_offer() {
        let (server_pk, server_sk) = server_keypair();
        let (ex_a, offer_a) = offer(&server_sk).unwrap();
        let (ex_b, offer_b) = offer(&server_sk).unwrap();
        assert_ne!(offer_a.pk, offer_b.pk);
        assert_ne!(ex_a.keys[0], ex_b.keys[0]);

        let (reply, _client) = client_accept(&server_pk, &ex_a);
        assert!(complete(&offer_a, &reply).is_ok());
        let err = complete(&offer_b, &reply)
            .err()
            .expect("reply to another offer must be refused")
            .to_string();
        assert!(err.contains("decryption"), "unexpected error: {err}");
    }

    #[test]
    fn invalid_replies_are_refused() {
        let (server_pk, server_sk) = server_keypair();
        let (ex, state) = offer(&server_sk).unwrap();
        let (valid, _client) = client_accept(&server_pk, &ex);
        let refuse = |reply: &KeyExchange| {
            complete(&state, reply)
                .err()
                .expect("invalid reply must be refused")
                .to_string()
        };

        let mut reply = valid.clone();
        reply.keys.truncate(1);
        assert!(refuse(&reply).contains("2 keys"));

        let mut reply = valid.clone();
        reply.keys.push(Bytes::from_static(b"extra"));
        assert!(refuse(&reply).contains("2 keys"));

        let mut reply = valid.clone();
        reply.version = 0;
        let err = refuse(&reply);
        assert!(
            err.contains("v0") && err.contains("v1"),
            "unclear error: {err}"
        );

        let mut reply = valid.clone();
        reply.version = state.advertised + 1;
        let err = refuse(&reply);
        assert!(
            err.contains(&reply.version.to_string()) && err.contains(&state.advertised.to_string()),
            "unclear error: {err}"
        );

        // Within a wider advertised range, a picked version above the
        // server's latest is refused: the server cannot speak it. The reply
        // is otherwise valid, so only the version check can refuse it.
        let (ex_wide, mut wide) = offer(&server_sk).unwrap();
        wide.advertised = KX_VERSION_LATEST + 1;
        let (mut reply, _client) = client_accept_for(&server_pk, &ex_wide, wide.advertised);
        reply.version = kx_version_for(wide.advertised) + 1;
        let err = complete(&wide, &reply)
            .err()
            .expect("a version above the server's latest must be refused")
            .to_string();
        assert!(
            err.contains(&reply.version.to_string())
                && err.contains(&kx_version_for(wide.advertised).to_string()),
            "unclear error: {err}"
        );

        let mut reply = valid.clone();
        reply.keys[0] = Bytes::from(vec![0u8; 31]);
        assert!(refuse(&reply).contains("pk length"));

        let mut reply = valid;
        reply.keys[1] = Bytes::from(vec![7u8; 48]);
        assert!(refuse(&reply).contains("decryption"));
    }
}
