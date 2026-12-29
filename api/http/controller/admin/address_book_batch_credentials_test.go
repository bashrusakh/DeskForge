package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func TestBatchCreateAddressBookCredentials(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.AddressBook{}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint{1, 2, 3} {
		if err := db.Create(&model.User{IdModel: model.IdModel{Id: id}, Username: fmt.Sprintf("batch-owner-%d", id)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	previousDB, previousServices, previousValidator := service.DB, service.AllService, global.Validator
	service.DB = db
	service.AllService = &service.Service{AddressBookService: &service.AddressBookService{}}
	global.ApiInitValidator()
	t.Cleanup(func() {
		service.DB, service.AllService, global.Validator = previousDB, previousServices, previousValidator
	})
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	existing := &model.AddressBook{Id: "device", UserId: 1, Hash: "existing", Tags: custom_types.AutoJson([]byte("[]"))}
	if err := service.AllService.AddressBookService.Create(existing); err != nil {
		t.Fatal(err)
	}
	var original model.AddressBook
	if err := db.First(&original, "row_id = ?", existing.RowId).Error; err != nil {
		t.Fatal(err)
	}
	call := func(created, skipped, failed int) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/admin/address_book/batchCreate", strings.NewReader(`{"id":"device","user_ids":[1,2,3],"hash":"new-protocol-hash","password":"new-protocol-password","tags":[]}`))
		c.Request.Header.Set("Content-Type", "application/json")
		(&AddressBook{}).BatchCreate(c)
		var envelope struct {
			Code int `json:"code"`
			Data struct {
				Created int `json:"created"`
				Skipped int `json:"skipped"`
				Failed  int `json:"failed"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || w.Code != http.StatusOK || envelope.Code != 0 ||
			envelope.Data.Created != created || envelope.Data.Skipped != skipped || envelope.Data.Failed != failed {
			t.Fatal("unexpected batch result")
		}
		for _, forbidden := range []string{"new-protocol-hash", "new-protocol-password", "enc:v1:"} {
			if strings.Contains(w.Body.String(), forbidden) {
				t.Fatal("batch response disclosed credentials")
			}
		}
	}
	t.Setenv(utils.SecretEncryptionKeyEnv, "")
	call(0, 1, 2)
	var count int64
	if err := db.Model(&model.AddressBook{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatal("failed batch wrote rows")
	}
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	call(2, 1, 0)
	var entries []model.AddressBook
	if err := db.Order("user_id").Find(&entries).Error; err != nil || len(entries) != 3 {
		t.Fatal("successful batch did not write expected rows")
	}
	if entries[0].Hash != original.Hash {
		t.Fatal("batch rewrote existing credential")
	}
	for _, entry := range entries[1:] {
		for _, value := range []struct{ stored, want string }{
			{entry.Hash, "new-protocol-hash"},
			{entry.Password, "new-protocol-password"},
		} {
			plain, err := utils.DecryptSecret(value.stored)
			if err != nil || plain != value.want || value.stored == value.want {
				t.Fatal("batch failed to encrypt credential")
			}
		}
	}
}
