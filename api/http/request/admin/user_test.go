package admin

import (
	"strings"
	"testing"

	"github.com/go-playground/validator/v10"
	"rustdesk-server/api/model"
)

func TestChangeCurPasswordFormValidation(t *testing.T) {
	validate := validator.New()
	tests := []struct {
		name  string
		form  ChangeCurPasswordForm
		valid bool
	}{
		{
			name: "accepts legacy old password longer than new password limit",
			form: ChangeCurPasswordForm{
				OldPassword: strings.Repeat("o", 33),
				NewPassword: strings.Repeat("n", 8),
			},
			valid: true,
		},
		{
			name: "keeps new password maximum length",
			form: ChangeCurPasswordForm{
				OldPassword: strings.Repeat("o", 33),
				NewPassword: strings.Repeat("n", 33),
			},
			valid: false,
		},
		{
			name: "allows omitted old password for accounts without local credentials",
			form: ChangeCurPasswordForm{NewPassword: "new-password"},
			valid: true,
		},
		{
			name: "keeps old password minimum length",
			form: ChangeCurPasswordForm{
				OldPassword: strings.Repeat("o", 3),
				NewPassword: strings.Repeat("n", 8),
			},
			valid: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := validate.Struct(tt.form) == nil; got != tt.valid {
				t.Fatalf("validation result = %t, want %t", got, tt.valid)
			}
		})
	}
}

func TestCreateUserFormPassword(t *testing.T) {
	validate := validator.New()
	for _, tc := range []struct {
		password string
		valid    bool
	}{
		{"", true}, // Existing SSO provisioning clients may omit the password.
		{"abc", false},
		{"abcd", true},
		{strings.Repeat("a", 32), true},
		{strings.Repeat("a", 33), false},
	} {
		f := CreateUserForm{
			UserForm: UserForm{Id: 99, Username: "operator", GroupId: 1, Status: model.COMMON_STATUS_ENABLE},
			Password: tc.password,
		}
		if got := validate.Struct(f) == nil; got != tc.valid {
			t.Errorf("password length %d: valid=%t, want %t", len(tc.password), got, tc.valid)
		}
		u := f.ToUser()
		if u.Id != 0 || u.Password != tc.password || u.Username != "operator" {
			t.Fatal("creation form did not map account credentials correctly")
		}
	}
}
