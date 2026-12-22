package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

// The admin panel learns whether the backup export is available from the same
// configuration response it already reads.
func TestAllConfigReportsBackupEnabled(t *testing.T) {
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })

	for _, enabled := range []bool{false, true} {
		global.Config = config.Config{
			Backup:   config.Backup{Enabled: enabled},
			Rustdesk: config.Rustdesk{RelayServer: "relay.example.com:21117"},
		}
		gin.SetMode(gin.TestMode)
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Request = httptest.NewRequest(http.MethodGet, "/api/admin/config/all", nil)
		(&Config{}).AllConfig(context)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		var payload struct {
			Data map[string]interface{} `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("invalid response: %v", err)
		}
		value, ok := payload.Data["backup_enabled"].(bool)
		if !ok || value != enabled {
			t.Fatalf("backup_enabled = %#v, want %v", payload.Data["backup_enabled"], enabled)
		}
	}
}
