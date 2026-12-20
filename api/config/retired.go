package config

import (
	"fmt"
	"os"
	"strconv"

	"github.com/spf13/viper"
)

const legacyPublicKey = "rustdesk.key"

// warnRetiredHeartbeatRate reports the removed per-IP HTTP heartbeat budget.
// HTTP heartbeats are coalesced in memory and drained by one writer, so the
// endpoint has no per-IP budget and the value is ignored.
func warnRetiredHeartbeatRate(v *viper.Viper) {
	const key = "app.heartbeat-rate-per-minute"
	if !v.IsSet(key) {
		return
	}
	fmt.Fprintln(os.Stderr, "Deprecated app.heartbeat-rate-per-minute / RUSTDESK_API_APP_HEARTBEAT_RATE_PER_MINUTE is ignored; HTTP heartbeats have no per-IP budget. Remove it from the configuration.")
}

func readLegacyPublicKey(v *viper.Viper) (string, error) {
	raw := v.Get(legacyPublicKey)
	if raw == nil {
		return "", nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("retired rustdesk.key must be a public-key string; configure rustdesk.key-file instead")
	}
	return value, nil
}

// CheckKeyGeneration runs before the bundled deployment writes any new native
// keypair. An old public key is not enough to recover its signing identity.
func CheckKeyGeneration(path string) error {
	v := viper.New()
	if err := readConfig(v, path); err != nil {
		return fmt.Errorf("read deployment configuration: %w", err)
	}
	value, err := readLegacyPublicKey(v)
	if err != nil {
		return err
	}
	if value != "" {
		return fmt.Errorf("retired rustdesk.key / RUSTDESK_API_RUSTDESK_KEY is set but the native keypair is missing; restore the original pair before removing the override; refusing to generate a new identity")
	}
	return nil
}

func checkLegacyPublicKey(v *viper.Viper, rd *Rustdesk) error {
	value, err := readLegacyPublicKey(v)
	if err != nil {
		return err
	}
	if value == "" {
		return nil
	}
	if ValidatePublicKeyMaterial(value) != nil || rd.RequirePublicKey() != nil || NormalizePublicKey(value) != rd.Key {
		return fmt.Errorf("retired rustdesk.key / RUSTDESK_API_RUSTDESK_KEY does not match a valid rustdesk.key-file; restore the original native keypair or configure its public-key file before removing the override")
	}
	fmt.Fprintln(os.Stderr, "Deprecated rustdesk.key / RUSTDESK_API_RUSTDESK_KEY matches the public-key file; remove the raw override.")
	return nil
}

func resolveLDAPTLS(v *viper.Viper, cfg *Ldap) error {
	const preferred = "ldap.tls-skip-verify"
	const legacy = "ldap.tls-verify"
	cfg.TlsSkipVerify = nil
	key := preferred
	if !v.IsSet(preferred) {
		if !v.IsSet(legacy) {
			return nil
		}
		key = legacy
	}
	value, err := strconv.ParseBool(v.GetString(key))
	if err != nil {
		return fmt.Errorf("invalid boolean for %s; configure ldap.tls-skip-verify explicitly", key)
	}
	if key == legacy {
		value = !value
	} else if value && !v.InConfig(preferred) && v.IsSet(legacy) {
		// Previously Viper did not unmarshal an environment-only preferred
		// name when it was absent from YAML. Do not newly override an explicit
		// legacy verification policy with an insecure value on upgrade.
		verified, err := strconv.ParseBool(v.GetString(legacy))
		if err != nil || verified {
			return fmt.Errorf("conflicting LDAP TLS settings: environment-only ldap.tls-skip-verify would override legacy certificate verification; remove ldap.tls-verify or explicitly configure the preferred setting in YAML after checking trust")
		}
	}
	cfg.TlsSkipVerify = &value
	if v.IsSet(legacy) {
		if key == legacy {
			fmt.Fprintln(os.Stderr, "Deprecated ldap.tls-verify / RUSTDESK_API_LDAP_TLS_VERIFY; migrate to ldap.tls-skip-verify (inverse of the old value).")
		} else {
			fmt.Fprintln(os.Stderr, "Deprecated ldap.tls-verify / RUSTDESK_API_LDAP_TLS_VERIFY is ignored because ldap.tls-skip-verify takes precedence; remove the legacy input.")
		}
	}
	return nil
}
