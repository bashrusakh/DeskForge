package config

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"
	"time"
)

func TestParseLicensePublicKey(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseLicensePublicKey(base64.StdEncoding.EncodeToString(pub))
	if err != nil {
		t.Fatalf("valid public key rejected: %v", err)
	}
	if !key.Equal(pub) {
		t.Fatal("decoded key differs")
	}
	for name, value := range map[string]string{
		"empty":       "",
		"not base64":  "!!!",
		"private key": base64.StdEncoding.EncodeToString(priv),
		"short":       base64.StdEncoding.EncodeToString(pub[:16]),
	} {
		if _, err := ParseLicensePublicKey(value); !errors.Is(err, ErrLicensePublicKeyInvalid) {
			t.Fatalf("%s: error = %v, want invalid key", name, err)
		}
	}
}

func TestLicensePublicKeyList(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(pub)
	other := base64.StdEncoding.EncodeToString(otherPub)

	cfg := License{PublicKeys: " " + encoded + " , ," + other + " "}
	if got := cfg.PublicKeyStrings(); len(got) != 2 || got[0] != encoded || got[1] != other {
		t.Fatalf("key list = %v", got)
	}
	keys, err := cfg.ParsePublicKeys()
	if err != nil || len(keys) != 2 {
		t.Fatalf("parsed keys = %d, err = %v", len(keys), err)
	}

	cfg.PublicKeys = encoded + "," + "broken"
	if _, err := cfg.ParsePublicKeys(); err == nil {
		t.Fatal("invalid key in list accepted")
	}

	if got := (License{}).PublicKeyStrings(); len(got) != 0 {
		t.Fatalf("empty config keys = %v", got)
	}
	if _, err := (License{}).ParsePublicKeys(); err != nil {
		t.Fatalf("empty config: %v", err)
	}
}

func TestLicenseClockSkew(t *testing.T) {
	if got := (License{}).EffectiveClockSkew(); got != DefaultLicenseClockSkew {
		t.Fatalf("default skew = %v", got)
	}
	if got := (License{ClockSkew: time.Minute}).EffectiveClockSkew(); got != time.Minute {
		t.Fatalf("configured skew = %v", got)
	}
	if got := (License{ClockSkew: -time.Minute}).EffectiveClockSkew(); got != DefaultLicenseClockSkew {
		t.Fatalf("negative skew = %v", got)
	}
}
