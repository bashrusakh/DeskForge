use crate::config::Config;
use base64::{engine::general_purpose::STANDARD as BASE64, Engine as _};
use libsodium_rs::crypto_secretbox as secretbox;
use std::sync::{Arc, RwLock};

lazy_static::lazy_static! {
    pub static ref TEMPORARY_PASSWORD:Arc<RwLock<String>> = Arc::new(RwLock::new(get_auto_password()));
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum VerificationMethod {
    OnlyUseTemporaryPassword,
    OnlyUsePermanentPassword,
    UseBothPasswords,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ApproveMode {
    Both,
    Password,
    Click,
}

fn get_auto_password() -> String {
    let len = temporary_password_length();
    if Config::get_bool_option(crate::config::keys::OPTION_ALLOW_NUMERNIC_ONE_TIME_PASSWORD) {
        Config::get_auto_numeric_password(len)
    } else {
        Config::get_auto_password(len)
    }
}

// Should only be called in server
pub fn update_temporary_password() {
    *TEMPORARY_PASSWORD.write().unwrap() = get_auto_password();
}

// Should only be called in server
pub fn temporary_password() -> String {
    TEMPORARY_PASSWORD.read().unwrap().clone()
}

fn verification_method() -> VerificationMethod {
    let method = Config::get_option("verification-method");
    if method == "use-temporary-password" {
        VerificationMethod::OnlyUseTemporaryPassword
    } else if method == "use-permanent-password" {
        VerificationMethod::OnlyUsePermanentPassword
    } else {
        VerificationMethod::UseBothPasswords // default
    }
}

pub fn temporary_password_length() -> usize {
    let length = Config::get_option("temporary-password-length");
    if length == "8" {
        8
    } else if length == "10" {
        10
    } else {
        6 // default
    }
}

pub fn temporary_enabled() -> bool {
    verification_method() != VerificationMethod::OnlyUsePermanentPassword
}

pub fn permanent_enabled() -> bool {
    verification_method() != VerificationMethod::OnlyUseTemporaryPassword
}

pub fn has_valid_password() -> bool {
    temporary_enabled() && !temporary_password().is_empty()
        || permanent_enabled() && Config::has_permanent_password()
}

pub fn approve_mode() -> ApproveMode {
    let mode = Config::get_option("approve-mode");
    if mode == "password" {
        ApproveMode::Password
    } else if mode == "click" {
        ApproveMode::Click
    } else {
        ApproveMode::Both
    }
}

pub fn hide_cm() -> bool {
    approve_mode() == ApproveMode::Password
        && verification_method() == VerificationMethod::OnlyUsePermanentPassword
        && crate::config::option2bool("allow-hide-cm", &Config::get_option("allow-hide-cm"))
}

const VERSION_LEN: usize = 2;
const FORMAT_V1: u8 = 1;

// Check if data is already encrypted by verifying:
// 1) version prefix "00"
// 2) valid base64 payload
// 3) decoded payload length >= secretbox::MACBYTES
//
// We intentionally avoid trying to decrypt here because key mismatch would cause
// false negatives.
// The decoded payload may be either legacy ciphertext or FORMAT_V1 || nonce || ciphertext.
// Reference: secretbox::seal returns ciphertext length = plaintext length + MACBYTES
// https://doc.libsodium.org/secret-key_cryptography/secretbox
fn is_encrypted(v: &[u8]) -> bool {
    if v.len() <= VERSION_LEN || !v.starts_with(b"00") {
        return false;
    }
    match BASE64.decode(&v[VERSION_LEN..]) {
        Ok(decoded) => decoded.len() >= libsodium_rs::crypto_secretbox::MACBYTES,
        Err(_) => false,
    }
}

pub fn encrypt_str_or_original(s: &str, version: &str, max_len: usize) -> Result<String, ()> {
    if is_encrypted(s.as_bytes()) {
        log::error!("Duplicate encryption!");
        return Ok(s.to_owned());
    }
    if s.chars().count() > max_len {
        return Ok(String::default());
    }
    if version == "00" && !s.is_empty() {
        return encrypt(s.as_bytes()).map(|encrypted| version.to_owned() + &encrypted);
    }
    Ok(s.to_owned())
}

// String: password
// bool: whether decryption is successful
// bool: whether should store to re-encrypt when load
// note: s.len() return length in bytes, s.chars().count() return char count
//       &[..2] return the left 2 bytes, s.chars().take(2) return the left 2 chars
pub fn decrypt_str_or_original(s: &str, current_version: &str) -> (String, bool, bool) {
    if s.len() > VERSION_LEN {
        if s.starts_with("00") {
            if let Ok(v) = decrypt(s[VERSION_LEN..].as_bytes()) {
                return (
                    String::from_utf8_lossy(&v).to_string(),
                    true,
                    "00" != current_version,
                );
            }
        }
    }

    // For values that already look encrypted (version prefix + base64), avoid
    // repeated store on each load when decryption fails.
    (
        s.to_owned(),
        false,
        !s.is_empty() && !is_encrypted(s.as_bytes()),
    )
}

pub fn encrypt_vec_or_original(v: &[u8], version: &str, max_len: usize) -> Result<Vec<u8>, ()> {
    if is_encrypted(v) {
        log::error!("Duplicate encryption!");
        return Ok(v.to_owned());
    }
    if v.len() > max_len {
        return Ok(vec![]);
    }
    if version == "00" && !v.is_empty() {
        let encrypted = encrypt(v)?;
        let mut result = version.as_bytes().to_vec();
        result.extend(encrypted.into_bytes());
        return Ok(result);
    }
    Ok(v.to_owned())
}

// Vec<u8>: password
// bool: whether decryption is successful
// bool: whether should store to re-encrypt when load
pub fn decrypt_vec_or_original(v: &[u8], current_version: &str) -> (Vec<u8>, bool, bool) {
    if v.len() > VERSION_LEN {
        let version = String::from_utf8_lossy(&v[..VERSION_LEN]);
        if version == "00" {
            if let Ok(v) = decrypt(&v[VERSION_LEN..]) {
                return (v, true, version != current_version);
            }
        }
    }

    // For values that already look encrypted (version prefix + base64), avoid
    // repeated store on each load when decryption fails.
    (v.to_owned(), false, !v.is_empty() && !is_encrypted(v))
}

fn encrypt(v: &[u8]) -> Result<String, ()> {
    if !v.is_empty() {
        symmetric_crypt(v, true).map(|v| BASE64.encode(v))
    } else {
        Err(())
    }
}

fn decrypt(v: &[u8]) -> Result<Vec<u8>, ()> {
    if !v.is_empty() {
        BASE64
            .decode(v)
            .map_err(|_| ())
            .and_then(|v| symmetric_crypt(&v, false))
    } else {
        Err(())
    }
}

// The machine id is the secretbox key material: pad short ids with zeroes and
// truncate long ones (Windows/macOS GUIDs) to KEYBYTES.
fn key_bytes_from_id(id: &[u8]) -> Vec<u8> {
    let mut keybuf = id.to_vec();
    keybuf.resize(secretbox::KEYBYTES, 0);
    keybuf
}

pub fn symmetric_crypt(data: &[u8], encrypt: bool) -> Result<Vec<u8>, ()> {
    let uuid = crate::get_uuid().map_err(|err| {
        log::error!("Failed to obtain password encryption key: {err}");
    })?;
    let key = secretbox::Key::from_bytes(&key_bytes_from_id(&uuid)).map_err(|_| ())?;

    if encrypt {
        let nonce = secretbox::Nonce::generate();
        let encrypted = secretbox::seal(data, &nonce, &key);
        let mut output = Vec::with_capacity(1 + nonce.as_bytes().len() + encrypted.len());
        output.push(FORMAT_V1);
        output.extend_from_slice(nonce.as_bytes());
        output.extend(encrypted);
        Ok(output)
    } else {
        let res = open_secretbox_payload(data, &key);
        #[cfg(not(any(target_os = "android", target_os = "ios")))]
        if res.is_err() {
            // Fallback: try pk if uuid decryption failed (in case encryption used pk due to machine_uid failure)
            if let Some(key_pair) = Config::get_existing_key_pair() {
                let pk = key_pair.1;
                if pk != uuid {
                    let pk_key =
                        secretbox::Key::from_bytes(&key_bytes_from_id(&pk)).map_err(|_| ())?;
                    return open_secretbox_payload(data, &pk_key);
                }
            }
        }
        res
    }
}

fn open_secretbox_payload(data: &[u8], key: &secretbox::Key) -> Result<Vec<u8>, ()> {
    if data.first() == Some(&FORMAT_V1)
        && data.len() >= 1 + secretbox::NONCEBYTES + secretbox::MACBYTES
    {
        let mut nonce = [0u8; secretbox::NONCEBYTES];
        nonce.copy_from_slice(&data[1..1 + secretbox::NONCEBYTES]);
        let nonce = secretbox::Nonce::from_bytes(nonce);
        if let Ok(decrypted) = secretbox::open(&data[1 + secretbox::NONCEBYTES..], &nonce, key) {
            return Ok(decrypted);
        }
    }

    let legacy_nonce = secretbox::Nonce::from_bytes([0; secretbox::NONCEBYTES]);
    secretbox::open(data, &legacy_nonce, key).map_err(|_| ())
}

#[cfg(test)]
mod test {
    #[test]
    fn legacy_storage_fixtures() {
        use super::*;

        // Fixed test key and ciphertexts produced by native libsodium 1.0.18.
        let key = secretbox::Key::from_bytes(&(0..32).collect::<Vec<u8>>()).unwrap();
        let expected = b"DeskForge compatibility";
        for storage in [
            "007syF+ir9/D+uJBpYRiJZIg5rgyrexc1UOXQRYEg236aNVh2cLpJR",
            "00AQABAgMEBQYHCAkKCwwNDg8QERITFBUWF+MBg+uJHFJAFt1gwQYw2AQamkskgaXQd94c7FEF/yvjO8cvs+VRRg==",
        ] {
            assert!(is_encrypted(storage.as_bytes()));
            let payload = BASE64.decode(&storage.as_bytes()[VERSION_LEN..]).unwrap();
            assert_eq!(open_secretbox_payload(&payload, &key).unwrap(), expected);
            let mut corrupted = payload;
            *corrupted.last_mut().unwrap() ^= 1;
            assert!(open_secretbox_payload(&corrupted, &key).is_err());
        }
    }

    #[test]
    fn machine_id_key_derivation() {
        use super::*;

        // Linux machine-id: exactly 32 hex characters, used as-is.
        let linux = b"0123456789abcdef0123456789abcdef";
        assert_eq!(key_bytes_from_id(linux), linux.to_vec());

        // Windows and macOS return 36-character GUID strings; the key is the
        // first 32 bytes.
        let windows = b"4c4c4544-0031-3510-8050-b4c04f4d4e32";
        let macos = b"564D1A2B-3C4D-5E6F-7081-92A3B4C5D6E7";
        assert_eq!(key_bytes_from_id(windows), windows[..32].to_vec());
        assert_eq!(key_bytes_from_id(macos), macos[..32].to_vec());

        // Case and dashes are part of the id, so they change the key.
        assert_ne!(
            key_bytes_from_id(windows),
            key_bytes_from_id(b"4C4C4544-0031-3510-8050-b4c04f4d4e32")
        );
        assert_ne!(
            key_bytes_from_id(windows),
            key_bytes_from_id(b"4c4c4544003135108050b4c04f4d4e32")
        );

        // Only the first 32 bytes matter: the GUID's last four characters do not.
        let mut tail_changed = windows.to_vec();
        tail_changed[32..].copy_from_slice(b"ffff");
        assert_eq!(key_bytes_from_id(windows), key_bytes_from_id(&tail_changed));
    }

    #[test]
    fn fixed_key_decrypts_legacy_and_v1_payloads() {
        use super::*;

        // Synthetic 32-hex machine id; never the host's.
        let key =
            secretbox::Key::from_bytes(&key_bytes_from_id(b"0123456789abcdef0123456789abcdef"))
                .unwrap();
        let data = b"DeskForge fixed-key fixture";

        let legacy = secretbox::seal(
            data,
            &secretbox::Nonce::from_bytes([0; secretbox::NONCEBYTES]),
            &key,
        );
        assert_eq!(open_secretbox_payload(&legacy, &key).unwrap(), data);

        let nonce = secretbox::Nonce::from_bytes([0x2a; secretbox::NONCEBYTES]);
        let mut v1 = vec![FORMAT_V1];
        v1.extend_from_slice(nonce.as_bytes());
        v1.extend(secretbox::seal(data, &nonce, &key));
        assert_eq!(open_secretbox_payload(&v1, &key).unwrap(), data);

        let wrong_key = secretbox::Key::from_bytes(&[0xff; secretbox::KEYBYTES]).unwrap();
        assert!(open_secretbox_payload(&legacy, &wrong_key).is_err());
        assert!(open_secretbox_payload(&v1, &wrong_key).is_err());
    }

    #[test]
    fn test() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;
        use rand::{thread_rng, Rng};
        use std::time::Instant;

        let version = "00";
        let max_len = 128;

        println!("test str");
        let data = "1ü1111";
        let encrypted = encrypt_str_or_original(data, version, max_len).unwrap();
        let (decrypted, succ, store) = decrypt_str_or_original(&encrypted, version);
        println!("data: {data}");
        println!("encrypted: {encrypted}");
        println!("decrypted: {decrypted}");
        assert_eq!(data, decrypted);
        assert_eq!(version, &encrypted[..2]);
        assert!(succ);
        assert!(!store);
        let (_, _, store) = decrypt_str_or_original(&encrypted, "99");
        assert!(store);
        assert!(!decrypt_str_or_original(&decrypted, version).1);
        assert_eq!(
            encrypt_str_or_original(&encrypted, version, max_len).unwrap(),
            encrypted
        );

        println!("test vec");
        let data: Vec<u8> = "1ü1111".as_bytes().to_vec();
        let encrypted = encrypt_vec_or_original(&data, version, max_len).unwrap();
        let (decrypted, succ, store) = decrypt_vec_or_original(&encrypted, version);
        println!("data: {data:?}");
        println!("encrypted: {encrypted:?}");
        println!("decrypted: {decrypted:?}");
        assert_eq!(data, decrypted);
        assert_eq!(version.as_bytes(), &encrypted[..2]);
        assert!(!store);
        assert!(succ);
        let (_, _, store) = decrypt_vec_or_original(&encrypted, "99");
        assert!(store);
        assert!(!decrypt_vec_or_original(&decrypted, version).1);
        assert_eq!(
            encrypt_vec_or_original(&encrypted, version, max_len).unwrap(),
            encrypted
        );

        println!("test original");
        let data = version.to_string() + "Hello World";
        let (decrypted, succ, store) = decrypt_str_or_original(&data, version);
        assert_eq!(data, decrypted);
        assert!(store);
        assert!(!succ);
        let verbytes = version.as_bytes();
        let data: Vec<u8> = vec![verbytes[0], verbytes[1], 1, 2, 3, 4, 5, 6];
        let (decrypted, succ, store) = decrypt_vec_or_original(&data, version);
        assert_eq!(data, decrypted);
        assert!(store);
        assert!(!succ);
        let (_, succ, store) = decrypt_str_or_original("", version);
        assert!(!store);
        assert!(!succ);
        let (_, succ, store) = decrypt_vec_or_original(&[], version);
        assert!(!store);
        assert!(!succ);
        let data = "1ü1111";
        assert_eq!(decrypt_str_or_original(data, version).0, data);
        let data: Vec<u8> = "1ü1111".as_bytes().to_vec();
        assert_eq!(decrypt_vec_or_original(&data, version).0, data);

        // Base64-shaped "00" prefixed values shorter than MACBYTES are treated
        // as original/plain values and should be stored.
        let data = "00YWJjZA==";
        let (decrypted, succ, store) = decrypt_str_or_original(data, version);
        assert_eq!(decrypted, data);
        assert!(!succ);
        assert!(store);
        let data = b"00YWJjZA==".to_vec();
        let (decrypted, succ, store) = decrypt_vec_or_original(&data, version);
        assert_eq!(decrypted, data);
        assert!(!succ);
        assert!(store);

        // When decoded length reaches MACBYTES, it is treated as encrypted-like
        // and should not trigger repeated store.
        let exact_mac = vec![0u8; libsodium_rs::crypto_secretbox::MACBYTES];
        let exact_mac_b64 = BASE64.encode(&exact_mac);
        let data = format!("00{exact_mac_b64}");
        let (_, succ, store) = decrypt_str_or_original(&data, version);
        assert!(!succ);
        assert!(!store);
        let data = data.into_bytes();
        let (_, succ, store) = decrypt_vec_or_original(&data, version);
        assert!(!succ);
        assert!(!store);

        println!("test speed");
        let test_speed = |len: usize, name: &str| {
            let mut data: Vec<u8> = vec![];
            let mut rng = thread_rng();
            for _ in 0..len {
                data.push(rng.gen_range(0..255));
            }
            let start: Instant = Instant::now();
            let encrypted = encrypt_vec_or_original(&data, version, len).unwrap();
            assert_ne!(data, decrypted);
            let t1 = start.elapsed();
            let start = Instant::now();
            let (decrypted, _, _) = decrypt_vec_or_original(&encrypted, version);
            let t2 = start.elapsed();
            assert_eq!(data, decrypted);
            println!("{name}");
            println!("encrypt:{:?}, decrypt:{:?}", t1, t2);

            let start: Instant = Instant::now();
            let encrypted = BASE64.encode(&data);
            let t1 = start.elapsed();
            let start = Instant::now();
            let decrypted = BASE64.decode(&encrypted).unwrap();
            let t2 = start.elapsed();
            assert_eq!(data, decrypted);
            println!("base64, encrypt:{:?}, decrypt:{:?}", t1, t2,);
        };
        test_speed(128, "128");
        test_speed(1024, "1k");
        test_speed(1024 * 1024, "1M");
        test_speed(10 * 1024 * 1024, "10M");
        test_speed(100 * 1024 * 1024, "100M");
    }

    #[test]
    fn test_is_encrypted() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;

        // Empty data should not be considered encrypted
        assert!(!is_encrypted(b""));
        assert!(!is_encrypted(b"0"));
        assert!(!is_encrypted(b"00"));

        // Data without "00" prefix should not be considered encrypted
        assert!(!is_encrypted(b"01abcd"));
        assert!(!is_encrypted(b"99abcd"));
        assert!(!is_encrypted(b"hello world"));

        // Data with "00" prefix but invalid base64 should not be considered encrypted
        assert!(!is_encrypted(b"00!!!invalid base64!!!"));
        assert!(!is_encrypted(b"00@#$%"));

        // Data with "00" prefix and valid base64 but shorter than MACBYTES is not encrypted
        assert!(!is_encrypted(b"00YWJjZA==")); // "abcd" in base64
        assert!(!is_encrypted(b"00SGVsbG8gV29ybGQ=")); // "Hello World" in base64

        // Data with "00" prefix and valid base64 with decoded len == MACBYTES is considered encrypted
        let exact_mac = vec![0u8; secretbox::MACBYTES];
        let exact_mac_b64 = BASE64.encode(&exact_mac);
        let exact_mac_candidate = format!("00{exact_mac_b64}");
        assert!(is_encrypted(exact_mac_candidate.as_bytes()));

        // Real encrypted data should be detected
        let version = "00";
        let max_len = 128;
        let encrypted_str = encrypt_str_or_original("1", version, max_len).unwrap();
        assert!(is_encrypted(encrypted_str.as_bytes()));
        let encrypted_vec = encrypt_vec_or_original(b"1", version, max_len).unwrap();
        assert!(is_encrypted(&encrypted_vec));

        // Original unencrypted data should not be detected as encrypted
        assert!(!is_encrypted(b"1"));
        assert!(!is_encrypted("1".as_bytes()));
    }

    #[test]
    fn test_encrypted_payload_min_len_macbytes() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;

        let version = "00";
        let max_len = 128;

        let encrypted_str = encrypt_str_or_original("1", version, max_len).unwrap();
        let decoded = BASE64
            .decode(&encrypted_str.as_bytes()[VERSION_LEN..])
            .unwrap();
        assert!(
            decoded.len() >= secretbox::MACBYTES,
            "decoded encrypted payload must be at least MACBYTES"
        );

        let encrypted_vec = encrypt_vec_or_original(b"1", version, max_len).unwrap();
        let decoded = BASE64.decode(&encrypted_vec[VERSION_LEN..]).unwrap();
        assert!(
            decoded.len() >= secretbox::MACBYTES,
            "decoded encrypted payload must be at least MACBYTES"
        );
    }

    #[test]
    fn test_encryption_uses_random_nonce() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;

        let data = b"test password 123";
        let encrypted1 = symmetric_crypt(data, true).unwrap();
        let encrypted2 = symmetric_crypt(data, true).unwrap();

        assert_eq!(encrypted1.first(), Some(&FORMAT_V1));
        assert_eq!(encrypted2.first(), Some(&FORMAT_V1));
        assert_eq!(
            encrypted1.len(),
            1 + secretbox::NONCEBYTES + data.len() + secretbox::MACBYTES
        );
        assert_ne!(encrypted1, encrypted2);
        assert_eq!(symmetric_crypt(&encrypted1, false).unwrap(), data);
        assert_eq!(symmetric_crypt(&encrypted2, false).unwrap(), data);
    }

    #[test]
    fn test_decrypt_legacy_zero_nonce_payload() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;

        let data = b"test password 123";
        let uuid = crate::get_uuid().unwrap();
        let mut keybuf = uuid.clone();
        keybuf.resize(secretbox::KEYBYTES, 0);
        let key = secretbox::Key::from_bytes(&keybuf).unwrap();
        let nonce = secretbox::Nonce::from_bytes([0; secretbox::NONCEBYTES]);
        let encrypted = secretbox::seal(data, &nonce, &key);

        assert_eq!(symmetric_crypt(&encrypted, false).unwrap(), data);
    }

    #[test]
    fn test_decrypt_legacy_payload_starting_with_v1_marker() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;

        let mut keybuf = crate::get_uuid().unwrap();
        keybuf.resize(secretbox::KEYBYTES, 0);
        let key = secretbox::Key::from_bytes(&keybuf).unwrap();
        let nonce = secretbox::Nonce::from_bytes([0; secretbox::NONCEBYTES]);

        for i in 0..=u16::MAX {
            let data = format!("legacy collision payload {i:05}");
            let encrypted = secretbox::seal(data.as_bytes(), &nonce, &key);
            if encrypted.first() == Some(&FORMAT_V1) {
                assert_eq!(symmetric_crypt(&encrypted, false).unwrap(), data.as_bytes());
                return;
            }
        }

        panic!("failed to find legacy payload starting with FORMAT_V1");
    }

    #[test]
    fn test_invalid_short_v1_payload_returns_error() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;

        let encrypted = vec![FORMAT_V1];

        assert!(symmetric_crypt(&encrypted, false).is_err());
    }

    #[test]
    fn test_decrypt_legacy_string_does_not_request_store() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;

        let data = "test password 123";
        let uuid = crate::get_uuid().unwrap();
        let mut keybuf = uuid.clone();
        keybuf.resize(secretbox::KEYBYTES, 0);
        let key = secretbox::Key::from_bytes(&keybuf).unwrap();
        let nonce = secretbox::Nonce::from_bytes([0; secretbox::NONCEBYTES]);
        let encrypted = secretbox::seal(data.as_bytes(), &nonce, &key);
        let encrypted = "00".to_owned() + &BASE64.encode(encrypted);

        let (decrypted, success, store) = decrypt_str_or_original(&encrypted, "00");

        assert_eq!(decrypted, data);
        assert!(success);
        assert!(!store);
    }

    #[test]
    fn test_decrypt_legacy_vec_does_not_request_store() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;

        let data = b"test password 123";
        let uuid = crate::get_uuid().unwrap();
        let mut keybuf = uuid.clone();
        keybuf.resize(secretbox::KEYBYTES, 0);
        let key = secretbox::Key::from_bytes(&keybuf).unwrap();
        let nonce = secretbox::Nonce::from_bytes([0; secretbox::NONCEBYTES]);
        let encrypted = secretbox::seal(data, &nonce, &key);
        let encrypted = ("00".to_owned() + &BASE64.encode(encrypted)).into_bytes();

        let (decrypted, success, store) = decrypt_vec_or_original(&encrypted, "00");

        assert_eq!(decrypted, data);
        assert!(success);
        assert!(!store);
    }

    // Test decryption fallback when data was encrypted with key_pair but decryption tries machine_uid first
    #[test]
    #[cfg(not(any(target_os = "android", target_os = "ios")))]
    fn test_decrypt_with_pk_fallback() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;

        let uuid = crate::get_uuid().unwrap();
        let pk = crate::config::Config::get_key_pair().unwrap().1;

        // Ensure uuid != pk, otherwise fallback branch won't be tested
        if uuid == pk {
            eprintln!("skip: uuid == pk, fallback branch won't be tested");
            return;
        }

        let data = b"test password 123";
        let nonce = secretbox::Nonce::from_bytes([0; secretbox::NONCEBYTES]);

        // Encrypt with pk (simulating machine_uid failure during encryption)
        let mut pk_keybuf = pk;
        pk_keybuf.resize(secretbox::KEYBYTES, 0);
        let pk_key = secretbox::Key::from_bytes(&pk_keybuf).unwrap();
        let encrypted = secretbox::seal(data, &nonce, &pk_key);

        // Decrypt using symmetric_crypt (should fallback to pk since uuid differs)
        let decrypted = super::symmetric_crypt(&encrypted, false);
        assert!(
            decrypted.is_ok(),
            "Decryption with pk fallback should succeed"
        );
        assert_eq!(decrypted.unwrap(), data);
    }

    #[test]
    #[cfg(not(any(target_os = "android", target_os = "ios")))]
    fn test_decrypt_v1_with_pk_fallback() {
        let _guard = crate::config::lock_config_test_state();
        use super::*;

        let uuid = crate::get_uuid().unwrap();
        let pk = crate::config::Config::get_key_pair().unwrap().1;

        if uuid == pk {
            eprintln!("skip: uuid == pk, fallback branch won't be tested");
            return;
        }

        let data = b"test password 123";
        let nonce = secretbox::Nonce::generate();

        let mut pk_keybuf = pk;
        pk_keybuf.resize(secretbox::KEYBYTES, 0);
        let pk_key = secretbox::Key::from_bytes(&pk_keybuf).unwrap();
        let ciphertext = secretbox::seal(data, &nonce, &pk_key);

        let mut encrypted = Vec::with_capacity(1 + secretbox::NONCEBYTES + ciphertext.len());
        encrypted.push(FORMAT_V1);
        encrypted.extend_from_slice(nonce.as_bytes());
        encrypted.extend(ciphertext);

        assert_eq!(super::symmetric_crypt(&encrypted, false).unwrap(), data);

        let encrypted_str = "00".to_owned() + &BASE64.encode(&encrypted);
        let (decrypted, success, store) = decrypt_str_or_original(&encrypted_str, "00");
        assert_eq!(decrypted.as_bytes(), data);
        assert!(success);
        assert!(!store);

        let encrypted_vec = encrypted_str.into_bytes();
        let (decrypted, success, store) = decrypt_vec_or_original(&encrypted_vec, "00");
        assert_eq!(decrypted, data);
        assert!(success);
        assert!(!store);
    }
}
