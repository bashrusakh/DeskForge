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
