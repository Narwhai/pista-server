package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"web-music-player/internal/auth"
)

// This is a synthetic HTTPS proxy and Go cookie-jar regression, not browser or
// WebView qualification. The test TLS client trusts only the test certificate.
func TestAuthSurvivesRuntimeRestartBehindPrefixedHTTPSProxy(t *testing.T) {
	var target atomic.Pointer[url.URL]
	proxy := &httputil.ReverseProxy{Rewrite: func(request *httputil.ProxyRequest) {
		endpoint := target.Load()
		if endpoint == nil {
			t.Error("proxy request before synthetic backend startup")
			return
		}
		request.SetURL(endpoint)
		request.Out.Host = request.In.Host
		request.Out.Header.Set("X-Forwarded-Proto", "https")
		request.Out.Header.Set("X-Forwarded-For", "198.51.100.20")
		request.Out.Header.Del("Forwarded")
		request.Out.Header.Del("X-Forwarded-Host")
		request.Out.Header.Del("X-Forwarded-Prefix")
	}}
	front := httptest.NewTLSServer(proxy)
	t.Cleanup(front.Close)
	config := runtimeTestConfig(t)
	config.HTTPDeployment.PublicBaseURL = front.URL + "/music/"
	runtime, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shutdownRuntime(t, runtime) })
	target.Store(&url.URL{Scheme: "http", Host: runtime.Addr().String()})
	firstAddress := runtime.Addr().String()
	client := front.Client()
	client.Timeout = 3 * time.Second
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client.Jar = jar
	do := func(method, path, body, bearer, csrf string, want int) []byte {
		t.Helper()
		request, err := http.NewRequest(method, front.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", front.URL)
		request.Header.Set("X-WMP-CSRF", "1")
		request.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		if csrf != "" {
			request.Header.Set("X-CSRF-Token", csrf)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		data, readErr := io.ReadAll(response.Body)
		closeErr := response.Body.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("read/close synthetic response: %v, %v", readErr, closeErr)
		}
		if response.StatusCode != want {
			t.Fatalf("%s %s status=%d; want %d", method, path, response.StatusCode, want)
		}
		if response.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("proxy response may be cached")
		}
		return data
	}
	store, err := auth.NewStore(context.Background(), runtime.db, time.Now, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	code, err := store.IssueCode(context.Background(), auth.Playback)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(struct {
		InstanceID string `json:"instance_id"`
		Code       string `json:"code"`
		ClientName string `json:"client_name"`
	}{store.InstanceID(), code.Code, "Synthetic HTTPS profile"})
	if err != nil {
		t.Fatal(err)
	}
	type sessionResponse struct {
		InstanceID  string `json:"instance_id"`
		AccessToken string `json:"access_token"`
		Client      struct {
			ID string `json:"id"`
		} `json:"client"`
	}
	var paired sessionResponse
	if err := json.Unmarshal(do("POST", "/music/api/auth/pair", string(body), "", "", 201), &paired); err != nil {
		t.Fatal(err)
	}
	if paired.InstanceID != store.InstanceID() || paired.Client.ID == "" || paired.AccessToken == "" {
		t.Fatal("pairing did not return a registered session")
	}
	refreshURL, err := url.Parse(front.URL + "/music/api/auth/refresh")
	if err != nil {
		t.Fatal(err)
	}
	cookies := jar.Cookies(refreshURL)
	if len(cookies) != 1 {
		t.Fatalf("HTTPS refresh cookie count=%d", len(cookies))
	}
	originalRefresh := cookies[0].Value
	songsURL, err := url.Parse(front.URL + "/music/api/songs")
	if err != nil {
		t.Fatal(err)
	}
	if len(jar.Cookies(songsURL)) != 0 {
		t.Fatal("refresh cookie escaped its endpoint scope")
	}
	do("GET", "/music/api/songs", "", "", "", 401)
	do("GET", "/music/api/songs", "", paired.AccessToken, "", 200)
	var challenge struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(do("GET", "/music/api/auth/refresh", "", "", "", 200), &challenge); err != nil {
		t.Fatal(err)
	}

	secondListener := runtimeTestListener(t)
	t.Cleanup(func() {
		if err := secondListener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close reserved restart listener: %v", err)
		}
	})
	shutdownRuntime(t, runtime)
	config.CacheDir = filepath.Join(t.TempDir(), "new-cache")
	restarted, err := Start(context.Background(), config, secondListener)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shutdownRuntime(t, restarted) })
	if firstAddress == restarted.Addr().String() {
		t.Fatal("restart did not exercise a new local backend port")
	}
	target.Store(&url.URL{Scheme: "http", Host: restarted.Addr().String()})
	do("GET", "/music/api/songs", "", paired.AccessToken, "", 200)
	var rotated sessionResponse
	data := do("POST", "/music/api/auth/refresh", "", "", challenge.CSRF, 200)
	if err := json.Unmarshal(data, &rotated); err != nil {
		t.Fatal(err)
	}
	if rotated.Client.ID != paired.Client.ID || rotated.InstanceID != paired.InstanceID || rotated.AccessToken == paired.AccessToken {
		t.Fatal("restart lost identity or refresh rotation")
	}
	cookies = jar.Cookies(refreshURL)
	if len(cookies) != 1 || cookies[0].Value == originalRefresh || bytes.Contains(data, []byte(cookies[0].Value)) {
		t.Fatal("refresh did not rotate privately through the HTTPS cookie")
	}
	operator, err := auth.NewStore(context.Background(), restarted.db, time.Now, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clients, err := operator.ListClients(context.Background())
	if err != nil || len(clients) != 1 || clients[0].ID != paired.Client.ID {
		t.Fatalf("persistent client registration count=%d, error=%v", len(clients), err)
	}
	if err := operator.RevokeClient(context.Background(), paired.Client.ID); err != nil {
		t.Fatal(err)
	}
	do("GET", "/music/api/songs", "", rotated.AccessToken, "", 401)
	do("GET", "/music/api/auth/refresh", "", "", "", 401)
}
