use libsodium_rs::{
    crypto_box, crypto_generichash, crypto_secretbox, crypto_sign,
    utils::{bin2hex, hex2bin},
};

// Fixed vectors generated with libsodium 1.0.18, not the new implementation.
const MESSAGE: &[u8] = b"DeskForge compatibility";

#[test]
fn legacy_signing_key_and_signed_message() {
    let seed: Vec<u8> = (0..32).collect();
    let (pk, sk) = crypto_sign::KeyPair::from_seed(&seed).unwrap().into_tuple();
    assert_eq!(
        bin2hex(sk.as_bytes()),
        "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f03a107bff3ce10be1d70dd18e74bc09967e4d6309ba50d5f1ddc8664125531b8"
    );
    let signed = crypto_sign::sign(MESSAGE, &sk).unwrap();
    assert_eq!(
        bin2hex(&signed),
        "a9645de2e9f1c5a06eaccc605281b6db59476a0fd6e10b3eef5352ce3716b9eed2b0263a733eef631e83bf860a4b0b76a0fddc777c0f8859578156953b1bec064465736b466f72676520636f6d7061746962696c697479"
    );
    assert_eq!(crypto_sign::verify(&signed, &pk).as_deref(), Some(MESSAGE));
}

#[test]
fn legacy_secretbox_ciphertext() {
    let key = crypto_secretbox::Key::from_bytes(&(0..32).collect::<Vec<u8>>()).unwrap();
    let nonce = crypto_secretbox::Nonce::from_bytes(std::array::from_fn(|i| i as u8));
    let ciphertext = crypto_secretbox::seal(MESSAGE, &nonce, &key);
    assert_eq!(
        bin2hex(&ciphertext),
        "e30183eb891c524016dd60c10630d8041a9a4b2481a5d077de1cec5105ff2be33bc72fb3e55146"
    );
    assert_eq!(
        crypto_secretbox::open(&ciphertext, &nonce, &key).unwrap(),
        MESSAGE
    );
    let mut invalid = ciphertext;
    invalid[0] ^= 1;
    assert!(crypto_secretbox::open(&invalid, &nonce, &key).is_err());
}

#[test]
fn legacy_public_key_box_ciphertext() {
    let sender = crypto_box::KeyPair::from_seed(&(0..32).collect::<Vec<u8>>()).unwrap();
    let receiver = crypto_box::KeyPair::from_seed(&(32..64).collect::<Vec<u8>>()).unwrap();
    let (sender_pk, sender_sk) = sender.into_tuple();
    let (receiver_pk, receiver_sk) = receiver.into_tuple();
    let nonce = crypto_box::Nonce::from_bytes_exact(std::array::from_fn(|i| i as u8));
    let ciphertext = crypto_box::seal(MESSAGE, &nonce, &receiver_pk, &sender_sk).unwrap();
    assert_eq!(
        bin2hex(&ciphertext),
        "3e6947f2104316f5422b294a0a946011a3ea73a04efafc21db8f87c5bfb89762c577a76bdc838d"
    );
    assert_eq!(
        crypto_box::open(&ciphertext, &nonce, &sender_pk, &receiver_sk).unwrap(),
        MESSAGE
    );
}

#[test]
fn legacy_keyed_blake2b() {
    let key: Vec<u8> = (0..32).collect();
    let mut state = crypto_generichash::State::new(Some(&key), 32).unwrap();
    state.update(b"DeskForge ");
    state.update(b"compatibility");
    assert_eq!(
        state.finalize(),
        hex2bin("414c8ed1812334074f0a844e83c6c829c516385ed665abc90252903abccaca39").unwrap()
    );
}

#[test]
fn legacy_key_exchange_payload_and_split_streams() {
    use hbb_common::tcp::{Encrypt, KxTranscript};

    let (sender_pk, _) = crypto_box::KeyPair::from_seed(&(0..32).collect::<Vec<u8>>())
        .unwrap()
        .into_tuple();
    let (_, receiver_sk) = crypto_box::KeyPair::from_seed(&(32..64).collect::<Vec<u8>>())
        .unwrap()
        .into_tuple();
    let mut key_box = hex2bin(
        "2245ef507f02f5aa9a91b9df005dd7a2ebcc9a043c59b30279728fe0ffe18029d44986ed4a48ce88b41c1e3cd5c7574d",
    )
    .unwrap();
    let key = Encrypt::decode(&key_box, sender_pk.as_bytes(), &receiver_sk).unwrap();
    assert_eq!(key.as_bytes(), (0..32).collect::<Vec<u8>>().as_slice());
    assert!(Encrypt::decode(&key_box, &sender_pk.as_bytes()[..31], &receiver_sk).is_err());
    for len in [0, 8, key_box.len() - 1] {
        assert!(Encrypt::decode(&key_box[..len], sender_pk.as_bytes(), &receiver_sk).is_err());
    }
    let mut oversized = key_box.clone();
    oversized.push(0);
    assert!(Encrypt::decode(&oversized, sender_pk.as_bytes(), &receiver_sk).is_err());
    key_box[0] ^= 1;
    assert!(Encrypt::decode(&key_box, sender_pk.as_bytes(), &receiver_sk).is_err());

    let transcript = KxTranscript {
        initiator_pk: &[1; 32],
        responder_pk: &[2; 32],
        advertised: 1,
        picked: 1,
    };
    let mut initiator = Encrypt::new_split(key.clone(), true, &transcript).unwrap();
    let mut responder = Encrypt::new_split(key, false, &transcript).unwrap();
    let forward = initiator.enc(MESSAGE);
    let backward = responder.enc(MESSAGE);
    assert_eq!(
        bin2hex(&forward),
        "64a8d549a67f8e8b7cc9e4b2c3ba25d1bff308e9a4507450b36274129014fb1063cb86c840936f"
    );
    assert_eq!(
        bin2hex(&backward),
        "e33486841a15f03658065ff35e66f00578e72790bd978c104268f9bf5129e2821805cacd635272"
    );
    let mut forward = hbb_common::bytes::BytesMut::from(forward.as_slice());
    let mut backward = hbb_common::bytes::BytesMut::from(backward.as_slice());
    responder.dec(&mut forward).unwrap();
    initiator.dec(&mut backward).unwrap();
    assert_eq!(&forward[..], MESSAGE);
    assert_eq!(&backward[..], MESSAGE);
}

#[test]
fn password_storage_keeps_legacy_and_current_formats() {
    use hbb_common::password_security::symmetric_crypt;

    let mut key_bytes = hbb_common::get_uuid().unwrap();
    key_bytes.resize(crypto_secretbox::KEYBYTES, 0);
    let key = crypto_secretbox::Key::from_bytes(&key_bytes).unwrap();
    let nonce = crypto_secretbox::Nonce::from_bytes([0; crypto_secretbox::NONCEBYTES]);
    let legacy = crypto_secretbox::seal(MESSAGE, &nonce, &key);
    assert_eq!(symmetric_crypt(&legacy, false).unwrap(), MESSAGE);

    let current = symmetric_crypt(MESSAGE, true).unwrap();
    assert_eq!(current[0], 1);
    assert_eq!(
        current.len(),
        1 + crypto_secretbox::NONCEBYTES + MESSAGE.len() + crypto_secretbox::MACBYTES
    );
    assert_eq!(symmetric_crypt(&current, false).unwrap(), MESSAGE);
}

#[test]
fn legacy_key_file_passes_cli_validation() {
    // Public, deterministic test fixture; never a deployment key.
    let secret = include_str!("fixtures/legacy-id-ed25519.txt").trim();
    let output = std::process::Command::new(env!("CARGO_BIN_EXE_rustdesk-utils"))
        .args([
            "validatekeypair",
            "A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg=",
            secret,
        ])
        .output()
        .unwrap();
    assert!(output.status.success());
    assert!(String::from_utf8_lossy(&output.stdout).contains("Key pair is VALID"));
}
