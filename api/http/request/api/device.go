package api

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// DeviceDeployForm is the stock client's deployment body: the device id it is
// about to register, the UUID and the Ed25519 public key. The service owns the
// grammar; the id is a peer id, the UUID accepts the bounded hex/base64
// representations of a device claim, and pk is standard base64 of exactly 32
// bytes.
type DeviceDeployForm struct {
	Id   string `json:"id"`
	Uuid string `json:"uuid"`
	Pk   string `json:"pk"`
}

// deviceCliKnownFields are the canonical JSON names DeviceCliForm decodes
// itself, stored lower-case: encoding/json matches object keys to struct fields
// case-insensitively, so a key is known exactly when its lower-case form is
// here. Every other key is captured in Unsupported: the stock client sends
// strategy and address-book parameters this server does not implement, and
// silently ignoring them would imply they were applied.
var deviceCliKnownFields = map[string]struct{}{
	"id":                {},
	"uuid":              {},
	"user_name":         {},
	"strategy_name":     {},
	"device_group_name": {},
	"note":              {},
	"device_username":   {},
	"device_name":       {},
}

// DeviceCliForm is the stock client's `--assign` body. Id and Uuid identify the
// claimed registration; the optional fields are pointers so an explicitly
// empty value (clear/unassign) is distinct from an omitted one (keep).
//
// StrategyName is accepted as a typed parameter but is not implemented, and
// Unsupported holds every other key the client sent (address_book_* and any
// future parameter), so the endpoint can report each one as unsupported
// instead of pretending it was applied. Values of unsupported keys are
// deliberately not retained.
type DeviceCliForm struct {
	Id              string  `json:"id"`
	Uuid            string  `json:"uuid"`
	UserName        *string `json:"user_name"`
	StrategyName    *string `json:"strategy_name"`
	DeviceGroupName *string `json:"device_group_name"`
	Note            *string `json:"note"`
	DeviceUsername  *string `json:"device_username"`
	DeviceName      *string `json:"device_name"`
	// Unsupported is every requested JSON key outside deviceCliKnownFields,
	// sorted for a deterministic response. It is never bound from JSON
	// directly.
	Unsupported []string `json:"-"`
}

// deviceCliCanonicalField returns the canonical name of a known key. Matching
// is case-insensitive, exactly like encoding/json's struct field matching, so a
// key can never be applied and reported unsupported at the same time.
func deviceCliCanonicalField(key string) (string, bool) {
	canonical := strings.ToLower(key)
	_, ok := deviceCliKnownFields[canonical]
	return canonical, ok
}

// UnmarshalJSON decodes the typed fields and records the remaining key names.
// It never keeps an unsupported value. Several case variants of one field are
// ambiguous (encoding/json would apply whichever came last while the other is
// also a requested parameter), so the whole body is rejected instead.
func (f *DeviceCliForm) UnmarshalJSON(data []byte) error {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	requested := make(map[string]struct{}, len(all))
	unsupported := make([]string, 0, len(all))
	for key := range all {
		canonical, ok := deviceCliCanonicalField(key)
		if !ok {
			unsupported = append(unsupported, key)
			continue
		}
		if _, duplicate := requested[canonical]; duplicate {
			return fmt.Errorf("parameter %q is ambiguous: several case variants", canonical)
		}
		requested[canonical] = struct{}{}
	}
	type plain DeviceCliForm
	var known plain
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	sort.Strings(unsupported)
	known.Unsupported = unsupported
	*f = DeviceCliForm(known)
	return nil
}
