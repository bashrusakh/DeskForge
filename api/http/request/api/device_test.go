package api

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestDeviceCliFormCapturesUnknownKeys pins that unimplemented parameters are
// kept by name (sorted) instead of silently ignored, while the typed optional
// fields keep their explicit-empty distinction.
func TestDeviceCliFormCapturesUnknownKeys(t *testing.T) {
	var form DeviceCliForm
	body := `{"id":"100","uuid":"abc","user_name":"owner","device_name":"",` +
		`"strategy_name":"default","address_book_name":"book","address_book_password":"secret","zeta":1}`
	if err := json.Unmarshal([]byte(body), &form); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if form.Id != "100" || form.Uuid != "abc" {
		t.Fatalf("identity = %q/%q", form.Id, form.Uuid)
	}
	if form.UserName == nil || *form.UserName != "owner" {
		t.Fatalf("user_name = %v", form.UserName)
	}
	if form.DeviceName == nil || *form.DeviceName != "" {
		t.Fatalf("device_name = %v, want an explicit empty value", form.DeviceName)
	}
	if form.StrategyName == nil || *form.StrategyName != "default" {
		t.Fatalf("strategy_name = %v", form.StrategyName)
	}
	want := []string{"address_book_name", "address_book_password", "zeta"}
	if !reflect.DeepEqual(form.Unsupported, want) {
		t.Fatalf("unsupported = %v, want %v", form.Unsupported, want)
	}
}

// TestDeviceCliFormMatchesKnownKeysCaseInsensitively pins the discriminating
// case: encoding/json applies case-variant keys to their struct fields, so the
// known-key list must agree and never report an applied field as unsupported.
func TestDeviceCliFormMatchesKnownKeysCaseInsensitively(t *testing.T) {
	var form DeviceCliForm
	body := `{"ID":"100","UUID":"abc","User_Name":"owner","NOTE":"hello"}`
	if err := json.Unmarshal([]byte(body), &form); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if form.Id != "100" || form.Uuid != "abc" {
		t.Fatalf("identity = %q/%q, want the case-variant values applied", form.Id, form.Uuid)
	}
	if form.UserName == nil || *form.UserName != "owner" {
		t.Fatalf("user_name = %v, want owner", form.UserName)
	}
	if form.Note == nil || *form.Note != "hello" {
		t.Fatalf("note = %v, want hello", form.Note)
	}
	if len(form.Unsupported) != 0 {
		t.Fatalf("unsupported = %v, want empty: every key was applied", form.Unsupported)
	}
}

// TestDeviceCliFormRejectsCaseVariantDuplicates pins that several case variants
// of one field are ambiguous, not last-one-wins: the whole body is rejected.
func TestDeviceCliFormRejectsCaseVariantDuplicates(t *testing.T) {
	for _, body := range []string{
		`{"note":"a","NOTE":"b"}`,
		`{"User_Name":"a","user_name":"b"}`,
		`{"ID":"1","id":"2"}`,
	} {
		var form DeviceCliForm
		if err := json.Unmarshal([]byte(body), &form); err == nil {
			t.Fatalf("unmarshal %s = %+v, want an ambiguity error", body, form)
		}
	}
	// Distinct fields written in another case are not duplicates.
	var form DeviceCliForm
	if err := json.Unmarshal([]byte(`{"ID":"1","UUID":"2"}`), &form); err != nil {
		t.Fatalf("distinct case-variant fields rejected: %v", err)
	}
}
