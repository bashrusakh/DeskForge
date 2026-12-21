use jsonwebtoken::{decode, Algorithm, DecodingKey, Validation};
#[cfg(test)]
use jsonwebtoken::{encode, EncodingKey, Header};
use once_cell::sync::Lazy;
use serde::{Deserialize, Serialize};
use std::env;
pub static SECRET: Lazy<String> =
    Lazy::new(|| env::var("RUSTDESK_API_JWT_KEY").unwrap_or_else(|_| "".to_string()));

// Struct representing the JWT payload
#[derive(Debug, Serialize, Deserialize)]
pub struct Claims {
    user_id: u32,
    exp: usize,
}

impl Claims {
    /// The account the verified session belongs to.
    pub(crate) fn user_id(&self) -> u32 {
        self.user_id
    }
}

#[cfg(test)]
pub fn generate_token(user_id: u32, exp: i64) -> Result<String, String> {
    generate_token_with_secret(user_id, exp, SECRET.as_bytes())
}

#[cfg(test)]
fn generate_token_with_secret(user_id: u32, exp: i64, secret: &[u8]) -> Result<String, String> {
    let key = EncodingKey::from_secret(secret).map_err(|e| e.to_string())?;
    let claims = Claims {
        user_id,
        exp: (chrono::Utc::now() + chrono::Duration::seconds(exp)).timestamp() as usize,
    };

    encode(&Header::default(), &claims, &key).map_err(|e| e.to_string())
}

// Verify JWT token
pub fn verify_token(token: &str) -> Result<Claims, String> {
    verify_token_with_secret(token, SECRET.as_bytes())
}

fn verify_token_with_secret(token: &str, secret: &[u8]) -> Result<Claims, String> {
    let key = DecodingKey::from_secret(secret).map_err(|_| "Invalid token".to_string())?;
    let validation = Validation::new(Algorithm::HS256);
    let decoded = decode::<Claims>(token, &key, &validation);
    match decoded {
        Ok(token_data) => {
            let now = chrono::Utc::now().timestamp() as usize;
            if token_data.claims.exp > now {
                Ok(token_data.claims)
            } else {
                Err("Token status invalid or expired".to_string())
            }
        }
        Err(_) => Err("Invalid token".to_string()),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const KEY: &[u8] = b"deskforge-test-only-hs256-key-0123456789";
    // Same deterministic HS256 fixture as api/lib/jwt/jwt_test.go (including Go's jti).
    const GO_TOKEN: &str = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJleHAiOjQxMDI0NDQ4MDAsImp0aSI6ImRlc2tmb3JnZS1pbnRlcm9wIiwidXNlcl9pZCI6NDJ9.AViSGlECZEjRk4PRjxtAyjD4u28uSB7wSQ_nJXKTGDs";

    #[test]
    fn accepts_go_hs256_token() {
        let claims = verify_token_with_secret(GO_TOKEN, KEY).unwrap();
        assert_eq!(claims.user_id, 42);
        assert_eq!(claims.exp, 4102444800);
    }

    #[test]
    fn generates_and_verifies_hs256_token() {
        let token = generate_token_with_secret(42, 300, KEY).unwrap();
        assert_eq!(verify_token_with_secret(&token, KEY).unwrap().user_id, 42);
    }

    #[test]
    fn rejects_expired_invalid_and_wrong_key_tokens() {
        let expired = generate_token_with_secret(42, -1, KEY).unwrap();
        assert!(verify_token_with_secret(&expired, KEY).is_err());
        assert!(verify_token_with_secret("invalid", KEY).is_err());
        assert!(verify_token_with_secret(GO_TOKEN, b"wrong-test-key").is_err());
    }

    #[test]
    fn rejects_empty_key_without_panicking() {
        assert!(generate_token_with_secret(42, 300, b"").is_err());
        assert!(verify_token_with_secret(GO_TOKEN, b"").is_err());
    }
}
