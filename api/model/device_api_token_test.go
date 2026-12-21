package model

import (
	"reflect"
	"testing"
)

func TestCanonicalDeviceTokenScopes(t *testing.T) {
	cases := []struct {
		name      string
		scopes    []string
		want      string
		wantValid bool
	}{
		{"nil", nil, "", false},
		{"empty", []string{}, "", false},
		{"unknown", []string{"devices:admin"}, "", false},
		{"empty value", []string{""}, "", false},
		{"read", []string{DeviceTokenScopeDevicesRead}, "devices:read", true},
		{"write", []string{DeviceTokenScopeDevicesWrite}, "devices:write", true},
		{
			"duplicates are removed and values sorted",
			[]string{DeviceTokenScopeDevicesWrite, DeviceTokenScopeDevicesRead, DeviceTokenScopeDevicesWrite},
			"devices:read,devices:write",
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := CanonicalDeviceTokenScopes(tc.scopes)
			if ok != tc.wantValid || got != tc.want {
				t.Fatalf("CanonicalDeviceTokenScopes(%v) = %q, %v; want %q, %v", tc.scopes, got, ok, tc.want, tc.wantValid)
			}
		})
	}
}

func TestDeviceTokenScopeLookup(t *testing.T) {
	stored := "devices:read,devices:write"
	scopes := ParseDeviceTokenScopes(stored)
	want := []string{DeviceTokenScopeDevicesRead, DeviceTokenScopeDevicesWrite}
	if !reflect.DeepEqual(scopes, want) {
		t.Fatalf("ParseDeviceTokenScopes(%q) = %v, want %v", stored, scopes, want)
	}
	if !DeviceTokenHasScope(scopes, DeviceTokenScopeDevicesRead) {
		t.Fatal("read scope missing")
	}
	if !DeviceTokenHasScope(scopes, DeviceTokenScopeDevicesWrite) {
		t.Fatal("write scope missing")
	}
	if DeviceTokenHasScope(scopes, "devices:admin") {
		t.Fatal("unknown scope reported present")
	}
	if got := ParseDeviceTokenScopes(""); got != nil {
		t.Fatalf("ParseDeviceTokenScopes(\"\") = %v, want nil", got)
	}
}
