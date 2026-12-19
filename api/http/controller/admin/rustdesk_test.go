package admin

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	apilogger "rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

const (
	managedMessageValidation = "invalid server command argument: ml: expected Y or N, got \"maybe\""
	managedMessageDelivery   = "Policy saved, but live application failed or is unknown; inspect current state before retrying"
	managedMessagePersist    = "Policy persistence failed; command was not sent"
	legacyMessagePersist     = "Command sent, but restart persistence failed; inspect current server state before retrying"
)

type sentServerCommand struct {
	port   int
	cmd    string
	option string
}

type sendCmdResult struct {
	httpStatus int
	code       int
	message    string
	data       json.RawMessage
}

func stringPtr(value string) *string {
	return &value
}

func setNativeStartupEnv(t *testing.T, value *string) {
	t.Helper()
	previous, hadPrevious := os.LookupEnv("DESKFORGE_NATIVE_STARTUP")
	if value == nil {
		if err := os.Unsetenv("DESKFORGE_NATIVE_STARTUP"); err != nil {
			t.Fatalf("unset DESKFORGE_NATIVE_STARTUP: %v", err)
		}
	} else if err := os.Setenv("DESKFORGE_NATIVE_STARTUP", *value); err != nil {
		t.Fatalf("set DESKFORGE_NATIVE_STARTUP: %v", err)
	}
	t.Cleanup(func() {
		if hadPrevious {
			_ = os.Setenv("DESKFORGE_NATIVE_STARTUP", previous)
		} else {
			_ = os.Unsetenv("DESKFORGE_NATIVE_STARTUP")
		}
	})
}

func setupServerCmdTest(t *testing.T, idPort, relayPort int) (*gorm.DB, *sql.DB) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.ServerCmdState{}); err != nil {
		t.Fatalf("migrate server command state: %v", err)
	}

	previousDB, previousServices := service.DB, service.AllService
	service.DB = db
	service.AllService = &service.Service{ServerCmdService: &service.ServerCmdService{}}
	t.Cleanup(func() {
		service.DB = previousDB
		service.AllService = previousServices
	})

	previousConfig := global.Config
	global.Config = config.Config{Admin: config.Admin{
		IdServerPort:    idPort,
		RelayServerPort: relayPort,
	}}
	t.Cleanup(func() { global.Config = previousConfig })

	previousLogger := global.Logger
	global.Logger = apilogger.Discard()
	t.Cleanup(func() { global.Logger = previousLogger })

	return db, sqlDB
}

func stubSendServerCommand(t *testing.T, fn func(port int, cmd, option string) (string, error)) {
	t.Helper()
	previous := sendServerCommand
	sendServerCommand = func(port int, command service.ServerCommand) (string, error) {
		return fn(port, command.Cmd(), command.Option())
	}
	t.Cleanup(func() { sendServerCommand = previous })
}

func postSendCmd(t *testing.T, body RustdeskCmd) sendCmdResult {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal command request: %v", err)
	}
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/admin/rustdesk/sendCmd", bytes.NewReader(payload))
	context.Request.Header.Set("Content-Type", "application/json")
	(&Rustdesk{}).SendCmd(context)

	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return sendCmdResult{
		httpStatus: recorder.Code,
		code:       envelope.Code,
		message:    envelope.Message,
		data:       envelope.Data,
	}
}

func countServerCmdStates(t *testing.T, db *gorm.DB, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.ServerCmdState{}).Where(query, args...).Count(&count).Error; err != nil {
		t.Fatalf("count server command state: %v", err)
	}
	return count
}

func TestSendCmdManagedValidationRefusal(t *testing.T) {
	setNativeStartupEnv(t, stringPtr("1"))
	for _, tc := range []struct {
		name        string
		target      string
		cmd         string
		option      string
		wantMessage string
	}{
		{
			name:        "invalid boolean policy",
			target:      model.ServerCmdTargetIdServer,
			cmd:         "ml",
			option:      "maybe",
			wantMessage: managedMessageValidation,
		},
		{
			name:        "invalid relay limit",
			target:      model.ServerCmdTargetRelayServer,
			cmd:         "ls",
			option:      "-1",
			wantMessage: "invalid server command argument: ls: invalid rate \"-1\"",
		},
		{
			name:        "invalid relay delay",
			target:      model.ServerCmdTargetRelayServer,
			cmd:         "t",
			option:      "0",
			wantMessage: "invalid native delay",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := setupServerCmdTest(t, 21116, 21117)
			sendCalls := 0
			stubSendServerCommand(t, func(port int, cmd, option string) (string, error) {
				sendCalls++
				return "ok", nil
			})

			result := postSendCmd(t, RustdeskCmd{Target: tc.target, Cmd: tc.cmd, Option: tc.option})
			if result.httpStatus != http.StatusOK || result.code != 101 || result.message != tc.wantMessage {
				t.Fatalf("response = HTTP %d code %d message %q, want HTTP 200 code 101 message %q",
					result.httpStatus, result.code, result.message, tc.wantMessage)
			}
			if sendCalls != 0 {
				t.Fatalf("send called %d times for refused validation, want 0", sendCalls)
			}
			if got := countServerCmdStates(t, db, "1 = 1"); got != 0 {
				t.Fatalf("persisted %d rows for refused validation, want 0", got)
			}
		})
	}
}

func TestSendCmdManagedPersistFailureDoesNotSend(t *testing.T) {
	setNativeStartupEnv(t, stringPtr("1"))
	_, sqlDB := setupServerCmdTest(t, 21116, 21117)
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	sendCalls := 0
	stubSendServerCommand(t, func(port int, cmd, option string) (string, error) {
		sendCalls++
		return "ok", nil
	})

	result := postSendCmd(t, RustdeskCmd{
		Target: model.ServerCmdTargetIdServer,
		Cmd:    "ml",
		Option: "Y",
	})
	if result.httpStatus != http.StatusOK || result.code != 101 || result.message != managedMessagePersist {
		t.Fatalf("response = HTTP %d code %d message %q, want HTTP 200 code 101 message %q",
			result.httpStatus, result.code, result.message, managedMessagePersist)
	}
	if sendCalls != 0 {
		t.Fatalf("send called %d times after persist failure, want 0", sendCalls)
	}
}

func TestSendCmdManagedDeliveryErrorKeepsPersistedPolicy(t *testing.T) {
	setNativeStartupEnv(t, stringPtr("1"))
	db, _ := setupServerCmdTest(t, 21116, 21117)

	sendCalls := 0
	var rowsAtSend int64
	var rowsErr error
	var sent sentServerCommand
	stubSendServerCommand(t, func(port int, cmd, option string) (string, error) {
		sendCalls++
		sent = sentServerCommand{port: port, cmd: cmd, option: option}
		rowsErr = db.Model(&model.ServerCmdState{}).
			Where("target = ? AND cmd = ? AND option = ?", model.ServerCmdTargetIdServer, "ml", "Y").
			Count(&rowsAtSend).Error
		return "", errors.New("hbbs unavailable")
	})

	result := postSendCmd(t, RustdeskCmd{
		Target: model.ServerCmdTargetIdServer,
		Cmd:    "ml",
		Option: "Y",
	})
	if result.httpStatus != http.StatusOK || result.code != 101 || result.message != managedMessageDelivery {
		t.Fatalf("response = HTTP %d code %d message %q, want HTTP 200 code 101 message %q",
			result.httpStatus, result.code, result.message, managedMessageDelivery)
	}
	if sendCalls != 1 {
		t.Fatalf("send called %d times, want 1", sendCalls)
	}
	if sent != (sentServerCommand{port: 21115, cmd: "ml", option: "Y"}) {
		t.Fatalf("send arguments = %+v, want mapped ID port and requested command", sent)
	}
	if rowsErr != nil {
		t.Fatalf("query persisted row during send: %v", rowsErr)
	}
	if rowsAtSend != 1 {
		t.Fatalf("policy rows at send = %d, want 1 (persisted before delivery)", rowsAtSend)
	}
	if got := countServerCmdStates(t, db, "target = ? AND cmd = ? AND option = ?",
		model.ServerCmdTargetIdServer, "ml", "Y"); got != 1 {
		t.Fatalf("persisted rows after delivery error = %d, want 1", got)
	}
}

func TestSendCmdManagedSuccessReturnsResult(t *testing.T) {
	setNativeStartupEnv(t, stringPtr("1"))
	db, _ := setupServerCmdTest(t, 21116, 21117)

	var rowsAtSend int64
	var rowsErr error
	stubSendServerCommand(t, func(port int, cmd, option string) (string, error) {
		rowsErr = db.Model(&model.ServerCmdState{}).
			Where("target = ? AND cmd = ? AND option = ?", model.ServerCmdTargetIdServer, "ml", "Y").
			Count(&rowsAtSend).Error
		return "pong", nil
	})

	result := postSendCmd(t, RustdeskCmd{
		Target: model.ServerCmdTargetIdServer,
		Cmd:    "ml",
		Option: "Y",
	})
	var gotResult string
	if err := json.Unmarshal(result.data, &gotResult); err != nil {
		t.Fatalf("decode command result %s: %v", result.data, err)
	}
	if result.httpStatus != http.StatusOK || result.code != 0 || gotResult != "pong" {
		t.Fatalf("response = HTTP %d code %d data %q, want HTTP 200 code 0 data %q",
			result.httpStatus, result.code, gotResult, "pong")
	}
	if rowsErr != nil {
		t.Fatalf("query persisted row during send: %v", rowsErr)
	}
	if rowsAtSend != 1 {
		t.Fatalf("policy rows at send = %d, want 1 (persisted before delivery)", rowsAtSend)
	}
	if got := countServerCmdStates(t, db, "target = ? AND cmd = ? AND option = ?",
		model.ServerCmdTargetIdServer, "ml", "Y"); got != 1 {
		t.Fatalf("persisted rows after successful send = %d, want 1", got)
	}
}

func TestSendCmdManagedRelayListRemovalWhenRelayUnavailable(t *testing.T) {
	setNativeStartupEnv(t, stringPtr("1"))
	for _, tc := range []struct {
		name   string
		option string
	}{
		{name: "remove one entry", option: "192.0.2.8"},
		{name: "clear all entries", option: "all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := setupServerCmdTest(t, 21116, 21117)
			if err := db.Create(&model.ServerCmdState{
				Target: model.ServerCmdTargetRelayServer,
				Cmd:    "blocklist-add",
				Option: "192.0.2.8",
			}).Error; err != nil {
				t.Fatalf("seed relay blocklist state: %v", err)
			}

			sendCalls := 0
			var rowsAtSend int64
			var rowsErr error
			stubSendServerCommand(t, func(port int, cmd, option string) (string, error) {
				sendCalls++
				rowsErr = db.Model(&model.ServerCmdState{}).
					Where("target = ?", model.ServerCmdTargetRelayServer).
					Count(&rowsAtSend).Error
				return "", errors.New("hbbr unavailable")
			})

			result := postSendCmd(t, RustdeskCmd{
				Target: model.ServerCmdTargetRelayServer,
				Cmd:    "Br",
				Option: tc.option,
			})
			if result.httpStatus != http.StatusOK || result.code != 101 || result.message != managedMessageDelivery {
				t.Fatalf("response = HTTP %d code %d message %q, want HTTP 200 code 101 message %q",
					result.httpStatus, result.code, result.message, managedMessageDelivery)
			}
			if sendCalls != 1 {
				t.Fatalf("send called %d times, want 1", sendCalls)
			}
			if rowsErr != nil {
				t.Fatalf("query relay rows during send: %v", rowsErr)
			}
			if rowsAtSend != 0 {
				t.Fatalf("relay blocklist rows at send = %d, want 0 (persisted before send)", rowsAtSend)
			}
			if got := countServerCmdStates(t, db, "target = ?", model.ServerCmdTargetRelayServer); got != 0 {
				t.Fatalf("remaining relay rows = %d, want 0", got)
			}
			if got := countServerCmdStates(t, db, "target = ? AND cmd = ?",
				model.ServerCmdTargetRelayServer, "blocklist-add"); got != 0 {
				t.Fatalf("remaining blocklist-add rows = %d, want 0", got)
			}
		})
	}
}

func TestSendCmdLegacyBehavior(t *testing.T) {
	for _, env := range []struct {
		name  string
		value *string
	}{
		{name: "empty environment", value: stringPtr("")},
		{name: "unset environment", value: nil},
	} {
		t.Run(env.name, func(t *testing.T) {
			setNativeStartupEnv(t, env.value)

			t.Run("success sends before persisting without managed validation", func(t *testing.T) {
				db, _ := setupServerCmdTest(t, 21116, 21117)
				var rowsAtSend int64
				var rowsErr error
				var sent []sentServerCommand
				stubSendServerCommand(t, func(port int, cmd, option string) (string, error) {
					sent = append(sent, sentServerCommand{port: port, cmd: cmd, option: option})
					rowsErr = db.Model(&model.ServerCmdState{}).Count(&rowsAtSend).Error
					return "pong", nil
				})

				result := postSendCmd(t, RustdeskCmd{
					Target: model.ServerCmdTargetIdServer,
					Cmd:    "ml",
					Option: "Y",
				})
				var gotResult string
				if err := json.Unmarshal(result.data, &gotResult); err != nil {
					t.Fatalf("decode command result %s: %v", result.data, err)
				}
				if result.httpStatus != http.StatusOK || result.code != 0 || gotResult != "pong" {
					t.Fatalf("response = HTTP %d code %d data %q, want HTTP 200 code 0 data %q",
						result.httpStatus, result.code, gotResult, "pong")
				}
				if rowsErr != nil {
					t.Fatalf("query rows during send: %v", rowsErr)
				}
				if rowsAtSend != 0 {
					t.Fatalf("rows at send = %d, want 0 (send must precede persistence)", rowsAtSend)
				}
				wantSent := []sentServerCommand{{port: 21115, cmd: "ml", option: "Y"}}
				if !reflect.DeepEqual(sent, wantSent) {
					t.Fatalf("send calls = %+v, want %+v", sent, wantSent)
				}
				if got := countServerCmdStates(t, db, "target = ? AND cmd = ? AND option = ?",
					model.ServerCmdTargetIdServer, "ml", "Y"); got != 1 {
					t.Fatalf("persisted rows after send = %d, want 1", got)
				}
			})

			t.Run("send failure returns raw error and does not persist", func(t *testing.T) {
				db, _ := setupServerCmdTest(t, 21116, 21117)
				const rawError = "connect to server command port: refused"
				sendCalls := 0
				stubSendServerCommand(t, func(port int, cmd, option string) (string, error) {
					sendCalls++
					return "", errors.New(rawError)
				})

				result := postSendCmd(t, RustdeskCmd{
					Target: model.ServerCmdTargetIdServer,
					Cmd:    "ml",
					Option: "Y",
				})
				if result.httpStatus != http.StatusOK || result.code != 101 || result.message != rawError {
					t.Fatalf("response = HTTP %d code %d message %q, want HTTP 200 code 101 message %q",
						result.httpStatus, result.code, result.message, rawError)
				}
				if sendCalls != 1 {
					t.Fatalf("send called %d times, want 1", sendCalls)
				}
				if got := countServerCmdStates(t, db, "1 = 1"); got != 0 {
					t.Fatalf("persisted %d rows after send failure, want 0", got)
				}
			})

			t.Run("persist failure after send returns exact message", func(t *testing.T) {
				_, sqlDB := setupServerCmdTest(t, 21116, 21117)
				if err := sqlDB.Close(); err != nil {
					t.Fatalf("close sqlite: %v", err)
				}
				sendCalls := 0
				stubSendServerCommand(t, func(port int, cmd, option string) (string, error) {
					sendCalls++
					return "pong", nil
				})

				result := postSendCmd(t, RustdeskCmd{
					Target: model.ServerCmdTargetIdServer,
					Cmd:    "ml",
					Option: "Y",
				})
				if result.httpStatus != http.StatusOK || result.code != 101 || result.message != legacyMessagePersist {
					t.Fatalf("response = HTTP %d code %d message %q, want HTTP 200 code 101 message %q",
						result.httpStatus, result.code, result.message, legacyMessagePersist)
				}
				if sendCalls != 1 {
					t.Fatalf("send called %d times, want 1", sendCalls)
				}
			})
		})
	}
}

func TestReplayServerCmdsLegacy(t *testing.T) {
	setNativeStartupEnv(t, nil)
	db, _ := setupServerCmdTest(t, 32116, 32118)

	seeded := []model.ServerCmdState{
		{Target: model.ServerCmdTargetIdServer, Cmd: "ml", Option: "Y"},
		{Target: "99999", Cmd: "rs", Option: "ignored"},
		{Target: model.ServerCmdTargetRelayServer, Cmd: "Ba", Option: "192.0.2.8"},
		{Target: model.ServerCmdTargetIdServer, Cmd: "must-login", Option: "N"},
	}
	for i := range seeded {
		if err := db.Create(&seeded[i]).Error; err != nil {
			t.Fatalf("seed server command state %d: %v", i, err)
		}
	}

	previousDelay := replayServerCmdsDelay
	replayServerCmdsDelay = 0
	t.Cleanup(func() { replayServerCmdsDelay = previousDelay })

	sentCh := make(chan sentServerCommand, len(seeded)+1)
	stubSendServerCommand(t, func(port int, cmd, option string) (string, error) {
		sentCh <- sentServerCommand{port: port, cmd: cmd, option: option}
		return "ok", nil
	})

	ReplayServerCmds()

	want := []sentServerCommand{
		{port: 32115, cmd: "ml", option: "Y"},
		{port: 32118, cmd: "Ba", option: "192.0.2.8"},
		{port: 32115, cmd: "must-login", option: "N"},
	}
	got := make([]sentServerCommand, 0, len(want))
	timeout := time.After(2 * time.Second)
	for len(got) < len(want) {
		select {
		case command := <-sentCh:
			got = append(got, command)
		case <-timeout:
			t.Fatalf("timed out waiting for replay; got %+v, want %+v", got, want)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("replay commands = %+v, want %+v", got, want)
	}
}
