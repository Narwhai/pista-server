package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"web-music-player/internal/models"
)

func requestServerInfo(t *testing.T, server *Server) *httptest.ResponseRecorder {
	t.Helper()
	router, err := NewRouter(server)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/server-info", nil)
	setTestProxyHeaders(request)
	router.ServeHTTP(response, request)
	return response
}

func TestServerInfoReportsIdentityCompatibilityAndImplementedCapabilities(t *testing.T) {
	server := newTestAPIServer(t)
	missingTool := filepath.Join(t.TempDir(), "missing-ffprobe")
	t.Setenv("FFPROBE_BIN", missingTool)
	server.aubioAvailable = func() bool { return false }
	instanceID, err := models.GetBackendInstanceID(context.Background(), server.db)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		response := requestServerInfo(t, server)
		if response.Code != http.StatusOK {
			t.Fatalf("server-info response = %d %s", response.Code, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("server-info headers = %v", response.Header())
		}
		var info ServerInfo
		if err := json.Unmarshal(response.Body.Bytes(), &info); err != nil {
			t.Fatal(err)
		}
		if info.InstanceID != instanceID || info.API.Name != "web-music-player" || info.API.Major != 2 || info.API.Minor != 0 {
			t.Fatalf("server info = %+v", info)
		}
		if info.Capabilities != (ServerCapabilities{ClientRegistration: true, BearerAuthentication: true}) {
			t.Fatalf("unimplemented or unavailable capabilities advertised: %+v", info.Capabilities)
		}
		// Absent boolean fields must not masquerade as explicit false values.
		var fields struct {
			Capabilities map[string]bool `json:"capabilities"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		for _, capability := range []string{
			"client_registration", "bearer_authentication", "media_tickets", "client_owned_queues", "ffprobe", "aubio",
		} {
			value, present := fields.Capabilities[capability]
			implemented := capability == "client_registration" || capability == "bearer_authentication"
			if !present || value != implemented {
				t.Fatalf("capability %q = %v, present=%v", capability, value, present)
			}
		}
		if strings.Contains(response.Body.String(), missingTool) || strings.Contains(response.Body.String(), "reason") {
			t.Fatalf("public bootstrap leaked tool lookup details: %s", response.Body.String())
		}
	}
	restored, err := models.GetBackendInstanceID(context.Background(), server.db)
	if err != nil || restored != instanceID {
		t.Fatalf("read-only bootstrap changed identity: %q, %v", restored, err)
	}
}

func TestServerInfoReportsOptionalToolsWithoutRunningThem(t *testing.T) {
	server := newTestAPIServer(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The test executable is only looked up; it must never run as ffprobe.
	t.Setenv("FFPROBE_BIN", executable)
	server.aubioAvailable = func() bool { return true }
	response := requestServerInfo(t, server)
	var info ServerInfo
	if err := json.Unmarshal(response.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || !info.Capabilities.FFprobe || !info.Capabilities.Aubio {
		t.Fatalf("tool capabilities = %+v, status=%d", info.Capabilities, response.Code)
	}
	if !info.Capabilities.ClientRegistration || !info.Capabilities.BearerAuthentication || info.Capabilities.MediaTickets || info.Capabilities.ClientOwnedQueues {
		t.Fatalf("tool availability enabled unrelated connection features: %+v", info.Capabilities)
	}
}

func TestServerInfoUsesItsRuntimeDatabaseNotTheGlobalStore(t *testing.T) {
	server := newTestAPIServer(t)
	expectedID, err := models.GetBackendInstanceID(context.Background(), server.db)
	if err != nil {
		t.Fatal(err)
	}
	other, err := models.OpenDatabase(context.Background(), filepath.Join(t.TempDir(), "other-instance.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := other.Close(); err != nil {
			t.Errorf("close other runtime database: %v", err)
		}
	})
	if err := models.InitializeSchema(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	previousDB := models.DB
	models.DB = other
	t.Cleanup(func() { models.DB = previousDB })
	response := requestServerInfo(t, server)
	var info ServerInfo
	if err := json.Unmarshal(response.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || info.InstanceID != expectedID {
		t.Fatalf("runtime-scoped identity = %q, status=%d; want %q", info.InstanceID, response.Code, expectedID)
	}
}

func TestServerInfoFailsRatherThanRepairingMissingIdentity(t *testing.T) {
	server := newTestAPIServer(t)
	if _, err := server.db.Exec("DELETE FROM backend_instance"); err != nil {
		t.Fatal(err)
	}
	response := requestServerInfo(t, server)
	if response.Code != http.StatusInternalServerError || response.Body.String() != `{"error":"server information unavailable"}` {
		t.Fatalf("missing identity response = %d %s", response.Code, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("bootstrap failure may be cached")
	}
	var identities int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM backend_instance").Scan(&identities); err != nil || identities != 0 {
		t.Fatalf("bootstrap repaired missing identity: count=%d, %v", identities, err)
	}
}

func TestServerInfoHonorsRequestCancellation(t *testing.T) {
	server := newTestAPIServer(t)
	router, err := NewRouter(server)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := httptest.NewRequest(http.MethodGet, "/api/server-info", nil).WithContext(ctx)
	setTestProxyHeaders(request)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "instance_id") {
		t.Fatalf("cancelled bootstrap returned usable server information: %d %s", response.Code, response.Body.String())
	}
}
