package router

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
)

// A loopback provider fixture for the authorization-code boundary. It issues
// signed ID tokens and validates the PKCE verifier; no external IdP is needed.
func newMFAOIDCProvider(t *testing.T) *httptest.Server {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	type grant struct {
		nonce, challenge, redirect string
	}
	var mu sync.Mutex
	grants := make(map[string]grant)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		issuer := "http://" + req.Host
		w.Header().Set("Content-Type", "application/json")
		var body any
		switch req.URL.Path {
		case "/.well-known/openid-configuration":
			body = map[string]any{
				"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
				"token_endpoint": issuer + "/token", "userinfo_endpoint": issuer + "/userinfo",
				"jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
			}
		case "/authorize":
			q := req.URL.Query()
			redirect, err := url.Parse(q.Get("redirect_uri"))
			if err != nil || redirect.String() != "http://deskforge.test/api/oidc/callback" ||
				q.Get("client_id") != "mfa-client" || q.Get("response_type") != "code" ||
				q.Get("state") == "" || q.Get("nonce") == "" || q.Get("code_challenge") == "" ||
				q.Get("code_challenge_method") != "S256" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			code := "grant-" + q.Get("state")
			mu.Lock()
			grants[code] = grant{q.Get("nonce"), q.Get("code_challenge"), redirect.String()}
			mu.Unlock()
			redirect.RawQuery = url.Values{"state": {q.Get("state")}, "code": {code}}.Encode()
			http.Redirect(w, req, redirect.String(), http.StatusFound)
			return
		case "/token":
			id, secret, ok := req.BasicAuth()
			if !ok {
				id, secret = req.FormValue("client_id"), req.FormValue("client_secret")
			}
			code := req.FormValue("code")
			mu.Lock()
			g, exists := grants[code]
			digest := sha256.Sum256([]byte(req.FormValue("code_verifier")))
			valid := exists && id == "mfa-client" && secret == "mfa-client-secret" &&
				req.FormValue("grant_type") == "authorization_code" && req.FormValue("redirect_uri") == g.redirect &&
				base64.RawURLEncoding.EncodeToString(digest[:]) == g.challenge
			if valid {
				delete(grants, code)
			}
			mu.Unlock()
			if !valid {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
				"iss": issuer, "aud": "mfa-client", "sub": "mfa-subject", "nonce": g.nonce,
				"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(),
			})
			token.Header["kid"] = "fixture"
			signed, err := token.SignedString(key)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			body = map[string]any{"access_token": "fixture-access", "token_type": "Bearer", "id_token": signed}
		case "/jwks":
			body = map[string]any{"keys": []map[string]string{{
				"kty": "RSA", "kid": "fixture", "alg": "RS256", "use": "sig",
				"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			}}}
		case "/userinfo":
			if !strings.EqualFold(req.Header.Get("Authorization"), "Bearer fixture-access") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			body = map[string]any{"sub": "mfa-subject", "preferred_username": "test"}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}
