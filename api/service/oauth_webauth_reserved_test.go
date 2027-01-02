package service

import (
	"testing"

	"rustdesk-server/api/model"
)

func TestOauthServiceRejectsReservedWebauthBeforeStorage(t *testing.T) {
	previousDB := DB
	DB = nil
	t.Cleanup(func() { DB = previousDB })

	svc := &OauthService{}
	for _, tc := range []struct {
		name      string
		run       func() error
		wantError string
	}{
		{
			name: "create rejected provider type",
			run: func() error {
				return svc.Create(&model.Oauth{
					OauthType: model.OauthTypeWebauth, ClientId: "client", ClientSecret: "secret",
				})
			},
			wantError: "invalid Oauth type",
		},
		{
			name: "create rejected webauth op",
			run: func() error {
				return svc.Create(&model.Oauth{
					OauthType: model.OauthTypeOidc, Op: model.OauthTypeWebauth, ClientId: "client", ClientSecret: "secret",
				})
			},
			wantError: "webauth is reserved for web SSO",
		},
		{
			name: "update rejected webauth op",
			run: func() error {
				return svc.Update(&model.Oauth{
					IdModel:   model.IdModel{Id: 1},
					OauthType: model.OauthTypeOidc, Op: model.OauthTypeWebauth, ClientId: "client", ClientSecret: "secret",
				})
			},
			wantError: "webauth is reserved for web SSO",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if err == nil || err.Error() != tc.wantError {
				t.Fatalf("error = %v, want %q", err, tc.wantError)
			}
		})
	}
}
