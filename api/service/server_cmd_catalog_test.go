package service

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestServerCommandCatalogUpdateAndReadErrors(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	previous := DB
	DB = db
	t.Cleanup(func() { DB = previous })
	if err := db.AutoMigrate(&model.ServerCmd{}); err != nil {
		t.Fatal(err)
	}
	svc := &ServerCmdService{}
	record := &model.ServerCmd{Cmd: "h", Alias: "help", Option: "old", Explain: "old", Target: model.ServerCmdTargetIdServer}
	if err := svc.Create(record); err != nil {
		t.Fatal(err)
	}
	record.Alias = ""
	record.Option = ""
	record.Explain = ""
	if err := svc.Update(record); err != nil {
		t.Fatal(err)
	}
	saved := svc.Info(record.Id)
	if saved.Alias != "" || saved.Option != "" || saved.Explain != "" || saved.Cmd != "h" || saved.Target != model.ServerCmdTargetIdServer {
		t.Fatal("command edit did not preserve cleared optional fields")
	}
	if res, err := svc.ListChecked(1, 10); err != nil || len(res.ServerCmds) != 1 {
		t.Fatalf("catalog read failed: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ListChecked(1, 10); err == nil {
		t.Fatal("catalog read swallowed database failure")
	}
}
