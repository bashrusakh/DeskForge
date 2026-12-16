package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

const testPrepareNativePublicKey = "5Qbwsde3unUcJBtrx9ZkvUmwFNoExHzpryHuPUdqlWM="

func TestPrepareNativeRequiresValidPublicKeyFile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		write   bool
		wantErr bool
	}{
		{name: "missing key file", wantErr: true},
		{name: "invalid key file", content: "invalid-key", write: true, wantErr: true},
		{name: "valid key file", content: testPrepareNativePublicKey + "\n", write: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := global.Config
			t.Cleanup(func() { global.Config = previous })
			keyPath := filepath.Join(t.TempDir(), "id_ed25519.pub")
			if tc.write {
				if err := os.WriteFile(keyPath, []byte(tc.content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			global.Config = config.Config{
				Rustdesk: config.Rustdesk{KeyFile: keyPath},
			}
			// InitGlobal logs and continues when loading fails; prepare-native
			// must still reject an unusable key file through RequirePublicKey.
			_ = global.Config.Rustdesk.LoadKeyFile()
			err := prepareNativeCmd.RunE(prepareNativeCmd, nil)
			if tc.wantErr {
				if err == nil {
					t.Fatal("prepare-native accepted an unusable key file")
				}
				if strings.Contains(err.Error(), testPrepareNativePublicKey) || strings.Contains(err.Error(), "invalid-key") {
					t.Fatal("key material included in diagnostics")
				}
				return
			}
			if err != nil {
				t.Fatalf("prepare-native rejected a valid key file: %v", err)
			}
			if got := global.Config.Rustdesk.Key; got != testPrepareNativePublicKey {
				t.Fatalf("loaded key = %q, want valid public key", got)
			}
		})
	}
}
