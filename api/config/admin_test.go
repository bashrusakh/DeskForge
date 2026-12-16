package config

import "testing"

func TestAdminInitInternalPort(t *testing.T) {
	if DefaultInternalPort != 21120 {
		t.Fatalf("DefaultInternalPort = %d, want 21120", DefaultInternalPort)
	}
	admin := Admin{}
	admin.Init()
	if admin.InternalPort != DefaultInternalPort {
		t.Fatalf("InternalPort = %d, want default %d", admin.InternalPort, DefaultInternalPort)
	}
	admin = Admin{InternalPort: 23456}
	admin.Init()
	if admin.InternalPort != 23456 {
		t.Fatalf("InternalPort = %d, want configured 23456", admin.InternalPort)
	}
}
