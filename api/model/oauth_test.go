package model

import (
	"reflect"
	"testing"
)

func TestFormatOauthInfoRejectsReservedWebauth(t *testing.T) {
	for _, tc := range []struct {
		name      string
		oauth     Oauth
		wantError string
	}{
		{
			name:      "webauth provider type",
			oauth:     Oauth{OauthType: OauthTypeWebauth},
			wantError: "invalid Oauth type",
		},
		{
			name:      "webauth op",
			oauth:     Oauth{OauthType: OauthTypeOidc, Op: OauthTypeWebauth},
			wantError: "webauth is reserved for web SSO",
		},
		{
			name:      "webauth op trimmed and case-folded",
			oauth:     Oauth{OauthType: OauthTypeOidc, Op: " WebAuth "},
			wantError: "webauth is reserved for web SSO",
		},
		{
			name:      "webauth op before fixed op rewrite",
			oauth:     Oauth{OauthType: OauthTypeGithub, Op: OauthTypeWebauth},
			wantError: "webauth is reserved for web SSO",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.oauth
			err := tc.oauth.FormatOauthInfo()
			if err == nil {
				t.Fatal("FormatOauthInfo succeeded, want rejection")
			}
			if err.Error() != tc.wantError {
				t.Fatalf("error = %q, want %q", err, tc.wantError)
			}
			if !reflect.DeepEqual(tc.oauth, before) {
				t.Fatalf("rejected input was partially mutated: got %+v, want %+v", tc.oauth, before)
			}
		})
	}
}

func TestFormatOauthInfoAcceptsProviderTypes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		oauth      Oauth
		wantOp     string
		wantIssuer string
	}{
		{
			name:   "github overwrites op",
			oauth:  Oauth{OauthType: OauthTypeGithub, Op: "custom"},
			wantOp: OauthTypeGithub,
		},
		{
			name:       "google sets default issuer",
			oauth:      Oauth{OauthType: OauthTypeGoogle},
			wantOp:     OauthTypeGoogle,
			wantIssuer: IssuerGoogle,
		},
		{
			name:   "linuxdo overwrites op",
			oauth:  Oauth{OauthType: OauthTypeLinuxdo, Op: "custom"},
			wantOp: OauthTypeLinuxdo,
		},
		{
			name:   "oidc keeps custom op",
			oauth:  Oauth{OauthType: OauthTypeOidc, Op: "custom"},
			wantOp: "custom",
		},
		{
			name:   "oidc defaults empty op",
			oauth:  Oauth{OauthType: OauthTypeOidc},
			wantOp: OauthTypeOidc,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.oauth.FormatOauthInfo(); err != nil {
				t.Fatalf("FormatOauthInfo: %v", err)
			}
			if tc.oauth.Op != tc.wantOp {
				t.Fatalf("Op = %q, want %q", tc.oauth.Op, tc.wantOp)
			}
			if tc.oauth.Issuer != tc.wantIssuer {
				t.Fatalf("Issuer = %q, want %q", tc.oauth.Issuer, tc.wantIssuer)
			}
			if tc.oauth.PkceEnable == nil || *tc.oauth.PkceEnable {
				t.Fatalf("PkceEnable = %v, want false default", tc.oauth.PkceEnable)
			}
			if tc.oauth.PkceMethod != PKCEMethodS256 {
				t.Fatalf("PkceMethod = %q, want %q", tc.oauth.PkceMethod, PKCEMethodS256)
			}
		})
	}
}
