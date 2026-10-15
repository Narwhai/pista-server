package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"web-music-player/internal/auth"
	"web-music-player/internal/httpsecurity"

	"github.com/gin-gonic/gin"
)

// These tests intentionally use the production transport and authorization
// middleware, never the credential-injecting handler-test router.
func authTestRouter(t *testing.T, server *Server) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router, err := NewRouter(server)
	if err != nil {
		t.Fatal(err)
	}
	return router
}

func authTestClock(t *testing.T, server *Server) *atomic.Int64 {
	t.Helper()
	clock := &atomic.Int64{}
	clock.Store(1800000000)
	server.now = func() time.Time { return time.Unix(clock.Load(), 0).UTC() }
	store, err := auth.NewStore(context.Background(), server.db, server.now, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server.auth = store
	return clock
}

func authTestCredentials(t *testing.T, server *Server, grants auth.Privileges) auth.Credentials {
	t.Helper()
	code, err := server.auth.IssueCode(context.Background(), grants)
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := server.auth.Redeem(context.Background(), server.auth.InstanceID(), code.Code, "Synthetic API client")
	if err != nil {
		t.Fatal(err)
	}
	return credentials
}

func authTestRequest(router http.Handler, method, path, body string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	setTestProxyHeaders(request)
	request.Header.Set("Origin", "https://test.example")
	request.Header.Set("X-WMP-CSRF", "1")
	request.Header.Set("Content-Type", "application/json")
	if mutate != nil {
		mutate(request)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func authTestBearer(token string) func(*http.Request) {
	return func(request *http.Request) { request.Header.Set("Authorization", "Bearer "+token) }
}

func authTestCookie(token string) func(*http.Request) {
	return func(request *http.Request) { request.AddCookie(&http.Cookie{Name: refreshCookieName, Value: token}) }
}

func authTestStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("HTTP status = %d, want %d; body = %s", response.Code, want, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("credential response protections: Cache-Control=%q Referrer-Policy=%q; want no-store/no-referrer", response.Header().Get("Cache-Control"), response.Header().Get("Referrer-Policy"))
	}
	if response.Header().Get("Access-Control-Allow-Origin") != "" || response.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Error("same-origin deployment must not emit CORS permissions")
	}
}

func authTestNoCredentials(t *testing.T, response *httptest.ResponseRecorder, secrets ...string) {
	t.Helper()
	if len(response.Header().Values("Set-Cookie")) != 0 {
		t.Error("failed or challenge request changed refresh cookie")
	}
	for _, key := range []string{"access_token", "refresh_token"} {
		if strings.Contains(response.Body.String(), `"`+key+`"`) {
			t.Errorf("non-issuance response contains %s", key)
		}
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(response.Body.String(), secret) {
			t.Error("response leaked supplied credential")
		}
	}
}

func authTestPairBody(t *testing.T, instance, code string) string {
	t.Helper()
	body, err := json.Marshal(pairingRequest{InstanceID: instance, Code: code, ClientName: "Synthetic browser"})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func authTestIssued(t *testing.T, response *httptest.ResponseRecorder, server *Server, grants auth.Privileges) (authResponse, *http.Cookie) {
	t.Helper()
	var result authResponse
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.InstanceID != server.auth.InstanceID() || result.TokenType != "Bearer" || result.AccessToken == "" || len(result.Client.ID) != 32 || result.Client.Name == "" || !slices.Equal(result.Client.Privileges, grants.Names()) {
		t.Error("issued identity, token type, or explicit grants do not match registration")
	}
	if !result.ExpiresAt.Equal(server.now().Add(auth.AccessLifetime)) || !result.SessionExpiresAt.Equal(server.now().Add(auth.SessionLifetime)) {
		t.Error("incorrect access or absolute session lifetime")
	}
	cookies := response.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("issued %d cookies, want exactly one", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != refreshCookieName || cookie.Value == "" || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Domain != "" || cookie.Path != server.httpPolicy.Prefix()+"/api/auth/refresh" {
		t.Error("refresh cookie violates the scoped browser credential contract")
	}
	if cookie.MaxAge != int(auth.IdleLifetime/time.Second) || !cookie.Expires.Equal(server.now().Add(auth.IdleLifetime)) {
		t.Error("refresh cookie must be bounded by idle and absolute deadlines")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 6 || fields["refresh_token"] != nil || strings.Contains(response.Body.String(), cookie.Value) {
		t.Error("issuance JSON contains unexpected fields or refresh credential")
	}
	return result, cookie
}

func TestAuthPairRegistrationAndScopedCookie(t *testing.T) {
	for _, prefix := range []string{"", "/music"} {
		t.Run("prefix="+prefix, func(t *testing.T) {
			server := newTestAPIServer(t)
			authTestClock(t, server)
			policy, err := httpsecurity.New(httpsecurity.Config{PublicBaseURL: "https://test.example" + prefix + "/", Transport: "trusted-proxy", TrustedProxies: []string{"127.0.0.1"}})
			if err != nil {
				t.Fatal(err)
			}
			server.httpPolicy = policy
			router := authTestRouter(t, server)
			code, err := server.auth.IssueCode(context.Background(), auth.Playback|auth.Directories)
			if err != nil {
				t.Fatal(err)
			}
			body := authTestPairBody(t, server.auth.InstanceID(), code.Code)
			response := authTestRequest(router, "POST", prefix+"/api/auth/pair", body, nil)
			authTestStatus(t, response, 201)
			issued, cookie := authTestIssued(t, response, server, auth.Playback|auth.Directories)
			if strings.Contains(response.Body.String(), code.Code) || issued.AccessToken == cookie.Value {
				t.Error("pairing secret leaked or access and refresh credentials reused")
			}
			authTestStatus(t, authTestRequest(router, "GET", prefix+"/api/songs", "", authTestBearer(issued.AccessToken)), 200)
			replay := authTestRequest(router, "POST", prefix+"/api/auth/pair", body, nil)
			authTestStatus(t, replay, 401)
			authTestNoCredentials(t, replay, code.Code, issued.AccessToken, cookie.Value)
			clients, err := server.auth.ListClients(context.Background())
			if err != nil || len(clients) != 1 {
				t.Fatalf("registration count = %d, err = %v; want singleton", len(clients), err)
			}
		})
	}
}

func TestAuthPairRejectsMalformedAndPrivilegeEscalation(t *testing.T) {
	cases := []struct {
		name   string
		body   func(string) string
		mutate func(*http.Request)
		status int
	}{
		{"empty", func(string) string { return "" }, nil, 400},
		{"broken-json", func(string) string { return "{" }, nil, 400},
		{"null", func(string) string { return "null" }, nil, 400},
		{"missing-fields", func(string) string { return `{}` }, nil, 400},
		{"null-field", func(body string) string { return strings.ReplaceAll(body, `"Synthetic browser"`, `null`) }, nil, 400},
		{"case-aliased-field", func(body string) string { return strings.ReplaceAll(body, `"code":`, `"Code":`) }, nil, 400},
		{"duplicate-field", func(body string) string { return `{"code":"wrong",` + strings.TrimPrefix(body, "{") }, nil, 400},
		{"escaped-duplicate-field", func(body string) string { return `{"\u0063ode":"wrong",` + strings.TrimPrefix(body, "{") }, nil, 400},
		{"array", func(string) string { return "[]" }, nil, 400},
		{"wrong-type", func(string) string { return `{"instance_id":1}` }, nil, 400},
		{"unknown-field", func(body string) string { return strings.TrimSuffix(body, "}") + `,"extra":true}` }, nil, 400},
		{"client-selected-grants", func(body string) string { return strings.TrimSuffix(body, "}") + `,"privileges":["admin"]}` }, nil, 400},
		{"second-json", func(body string) string { return body + `{}` }, nil, 400},
		{"trailing-garbage", func(body string) string { return body + `secret` }, nil, 400},
		{"over-4KiB", func(body string) string { return body + strings.Repeat(" ", 4096) }, nil, 400},
		{"no-content-type", nil, func(r *http.Request) { r.Header.Del("Content-Type") }, 400},
		{"text-content-type", nil, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 400},
		{"duplicate-content-type", nil, func(r *http.Request) { r.Header.Add("Content-Type", "application/json") }, 400},
		{"query", nil, func(r *http.Request) { r.URL.RawQuery = "code=synthetic-query-secret" }, 400},
		{"empty-query", nil, func(r *http.Request) { r.URL.ForceQuery = true }, 400},
		{"unexpected-bearer", nil, authTestBearer("synthetic-secret"), 400},
		{"empty-authorization", nil, func(r *http.Request) { r.Header.Set("Authorization", "") }, 400},
		{"duplicate-cookie", nil, func(r *http.Request) { authTestCookie("one")(r); authTestCookie("two")(r) }, 400},
		{"instance-mismatch", nil, nil, 401},
		{"empty-name", func(body string) string { return strings.ReplaceAll(body, "Synthetic browser", "") }, nil, 400},
		{"long-name", func(body string) string {
			return strings.ReplaceAll(body, "Synthetic browser", strings.Repeat("x", 129))
		}, nil, 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newTestAPIServer(t)
			code, err := server.auth.IssueCode(context.Background(), auth.Playback)
			if err != nil {
				t.Fatal(err)
			}
			instance := server.auth.InstanceID()
			if tc.name == "instance-mismatch" {
				instance = strings.Repeat("0", 32)
			}
			body := authTestPairBody(t, instance, code.Code)
			if tc.body != nil {
				body = tc.body(body)
			}
			response := authTestRequest(authTestRouter(t, server), "POST", "/api/auth/pair", body, tc.mutate)
			authTestStatus(t, response, tc.status)
			authTestNoCredentials(t, response, code.Code)
			// A rejected HTTP envelope must not consume the operator's code.
			if _, err := server.auth.Redeem(context.Background(), server.auth.InstanceID(), code.Code, "Still redeemable"); err != nil {
				t.Fatalf("rejected request consumed or locked the valid code: %v", err)
			}
		})
	}
}

func TestAuthBrowserAndTransportBoundary(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*http.Request)
	}{
		{"missing-origin", func(r *http.Request) { r.Header.Del("Origin") }},
		{"foreign-origin", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }},
		{"null-origin", func(r *http.Request) { r.Header.Set("Origin", "null") }},
		{"wildcard-origin", func(r *http.Request) { r.Header.Set("Origin", "*") }},
		{"duplicate-origin", func(r *http.Request) { r.Header.Add("Origin", "https://test.example") }},
		{"missing-csrf", func(r *http.Request) { r.Header.Del("X-WMP-CSRF") }},
		{"wrong-csrf", func(r *http.Request) { r.Header.Set("X-WMP-CSRF", "0") }},
		{"duplicate-csrf", func(r *http.Request) { r.Header.Add("X-WMP-CSRF", "1") }},
		{"cross-site-fetch", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }},
		{"same-site-fetch", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }},
		{"untrusted-peer", func(r *http.Request) { r.RemoteAddr = "192.0.2.1:12345" }},
		{"host-mismatch", func(r *http.Request) { r.Host = "evil.example" }},
		{"missing-forwarded-proto", func(r *http.Request) { r.Header.Del("X-Forwarded-Proto") }},
		{"cleartext-forwarded-proto", func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "http") }},
		{"duplicate-forwarded-proto", func(r *http.Request) { r.Header.Add("X-Forwarded-Proto", "https") }},
		{"missing-source", func(r *http.Request) { r.Header.Del("X-Forwarded-For") }},
		{"forwarded-chain", func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.1, 127.0.0.1") }},
		{"duplicate-forwarded-source", func(r *http.Request) { r.Header.Add("X-Forwarded-For", "192.0.2.1") }},
		{"forged-forwarded", func(r *http.Request) { r.Header.Set("Forwarded", "proto=https;host=test.example") }},
		{"forged-host", func(r *http.Request) { r.Header.Set("X-Forwarded-Host", "test.example") }},
		{"forged-prefix", func(r *http.Request) { r.Header.Set("X-Forwarded-Prefix", "/") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newTestAPIServer(t)
			router := authTestRouter(t, server)
			credentials := authTestCredentials(t, server, auth.Playback)
			csrf := authTestChallenge(t, router, credentials.RefreshToken)
			for _, endpoint := range []string{"/api/auth/pair", "/api/auth/refresh"} {
				response := authTestRequest(router, "POST", endpoint, `{}`, func(r *http.Request) {
					authTestCookie(credentials.RefreshToken)(r)
					r.Header.Set("X-CSRF-Token", csrf)
					tc.mutate(r)
				})
				authTestStatus(t, response, 403)
				authTestNoCredentials(t, response, credentials.RefreshToken, credentials.AccessToken)
			}
			// Ordinary bearer routes also reject forged transport/origin metadata;
			// absence of Origin or browser CSRF headers is allowed for native clients.
			if tc.name != "missing-origin" && !strings.Contains(tc.name, "csrf") {
				response := authTestRequest(router, "GET", "/api/songs", "", func(r *http.Request) { authTestBearer(credentials.AccessToken)(r); tc.mutate(r) })
				authTestStatus(t, response, 403)
			}
		})
	}
}

func authTestChallenge(t *testing.T, router http.Handler, refresh string) string {
	t.Helper()
	response := authTestRequest(router, "GET", "/api/auth/refresh", "", authTestCookie(refresh))
	authTestStatus(t, response, 200)
	authTestNoCredentials(t, response, refresh)
	var result struct {
		InstanceID string `json:"instance_id"`
		CSRF       string `json:"csrf_token"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.CSRF == "" || result.InstanceID == "" {
		t.Fatalf("invalid CSRF challenge: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil || len(fields) != 2 {
		t.Fatalf("challenge must contain only instance and CSRF: %v", err)
	}
	return result.CSRF
}

func authTestRotate(router http.Handler, refresh, csrf string) *httptest.ResponseRecorder {
	return authTestRequest(router, "POST", "/api/auth/refresh", "", func(r *http.Request) { authTestCookie(refresh)(r); r.Header.Set("X-CSRF-Token", csrf) })
}

func TestAuthRefreshConcurrentRotationAndReplayRevocation(t *testing.T) {
	server := newTestAPIServer(t)
	clock := authTestClock(t, server)
	router := authTestRouter(t, server)
	credentials := authTestCredentials(t, server, auth.Playback)
	other := authTestCredentials(t, server, auth.Playback)
	csrf := authTestChallenge(t, router, credentials.RefreshToken)
	if repeat := authTestChallenge(t, router, credentials.RefreshToken); repeat != csrf {
		t.Error("GET challenge rotated or changed the current refresh credential")
	}
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 8)
	for range 8 {
		go func() { <-start; responses <- authTestRotate(router, credentials.RefreshToken, csrf) }()
	}
	close(start)
	var winner authResponse
	var current *http.Cookie
	successes, conflicts := 0, 0
	for range 8 {
		response := <-responses
		switch response.Code {
		case 200:
			successes++
			authTestStatus(t, response, 200)
			winner, current = authTestIssued(t, response, server, auth.Playback)
		case 409:
			conflicts++
			authTestStatus(t, response, 409)
			authTestNoCredentials(t, response, credentials.AccessToken, credentials.RefreshToken)
		default:
			t.Errorf("concurrent rotation = %d, want 200 or 409", response.Code)
		}
	}
	if successes != 1 || conflicts != 7 || current == nil {
		t.Fatalf("rotation successes=%d conflicts=%d, want exactly 1/7", successes, conflicts)
	}
	if winner.AccessToken == credentials.AccessToken || current.Value == credentials.RefreshToken || winner.Client.ID != credentials.Client.ID {
		t.Error("rotation must replace both secrets, not the registered identity")
	}
	for _, token := range []string{credentials.AccessToken, winner.AccessToken} {
		authTestStatus(t, authTestRequest(router, "GET", "/api/songs", "", authTestBearer(token)), 200)
	}
	clock.Add(9)
	conflict := authTestRotate(router, credentials.RefreshToken, csrf)
	authTestStatus(t, conflict, 409)
	authTestNoCredentials(t, conflict)
	clock.Add(1)
	replay := authTestRotate(router, credentials.RefreshToken, csrf)
	authTestStatus(t, replay, 401)
	authTestNoCredentials(t, replay)
	for _, token := range []string{credentials.AccessToken, winner.AccessToken} {
		authTestStatus(t, authTestRequest(router, "GET", "/api/songs", "", authTestBearer(token)), 401)
	}
	authTestStatus(t, authTestRequest(router, "GET", "/api/auth/refresh", "", authTestCookie(current.Value)), 401)
	authTestStatus(t, authTestRequest(router, "GET", "/api/songs", "", authTestBearer(other.AccessToken)), 200)
}

func TestAuthRefreshValidationAndUnknownCannotRevoke(t *testing.T) {
	server := newTestAPIServer(t)
	router := authTestRouter(t, server)
	credentials := authTestCredentials(t, server, auth.Playback)
	other := authTestCredentials(t, server, auth.Playback)
	csrf := authTestChallenge(t, router, credentials.RefreshToken)
	otherCSRF := authTestChallenge(t, router, other.RefreshToken)
	cases := []struct {
		name, body string
		mutate     func(*http.Request)
		status     int
	}{
		{"missing-cookie", "", func(r *http.Request) { r.Header.Del("Cookie") }, 401},
		{"missing-token", "", func(r *http.Request) { r.Header.Del("X-CSRF-Token") }, 403},
		{"wrong-token", "", func(r *http.Request) { r.Header.Set("X-CSRF-Token", "synthetic-wrong") }, 403},
		{"other-session-token", "", func(r *http.Request) { r.Header.Set("X-CSRF-Token", otherCSRF) }, 403},
		{"duplicate-token", "", func(r *http.Request) { r.Header.Add("X-CSRF-Token", csrf) }, 403},
		{"body-json", `{}`, nil, 400},
		{"body-whitespace", " ", nil, 400},
		{"query", "", func(r *http.Request) { r.URL.RawQuery = "x=synthetic-secret" }, 400},
		{"empty-query", "", func(r *http.Request) { r.URL.ForceQuery = true }, 400},
		{"authorization", "", authTestBearer(credentials.AccessToken), 400},
		{"duplicate-cookie", "", authTestCookie(credentials.RefreshToken), 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := authTestRequest(router, "POST", "/api/auth/refresh", tc.body, func(r *http.Request) {
				authTestCookie(credentials.RefreshToken)(r)
				r.Header.Set("X-CSRF-Token", csrf)
				if tc.mutate != nil {
					tc.mutate(r)
				}
			})
			authTestStatus(t, response, tc.status)
			authTestNoCredentials(t, response, credentials.AccessToken, credentials.RefreshToken)
		})
	}
	unknown := strings.Repeat("A", 43)
	digest := sha256.Sum256([]byte("wmp-auth-v1\x00csrf\x00" + server.auth.InstanceID() + "\x00" + unknown))
	response := authTestRotate(router, unknown, base64.RawURLEncoding.EncodeToString(digest[:]))
	authTestStatus(t, response, 401)
	authTestNoCredentials(t, response, unknown)
	authTestStatus(t, authTestRequest(router, "GET", "/api/songs", "", authTestBearer(credentials.AccessToken)), 200)
	// A native reload may omit Origin, but still must supply the custom header.
	response = authTestRequest(router, "GET", "/api/auth/refresh", "", func(r *http.Request) { authTestCookie(credentials.RefreshToken)(r); r.Header.Del("Origin") })
	authTestStatus(t, response, 200)
	authTestNoCredentials(t, response)
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del("X-WMP-CSRF") },
		func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
	} {
		response := authTestRequest(router, "GET", "/api/auth/refresh", "", func(r *http.Request) { authTestCookie(credentials.RefreshToken)(r); mutate(r) })
		authTestStatus(t, response, 403)
		authTestNoCredentials(t, response)
	}
	authTestStatus(t, authTestRotate(router, credentials.RefreshToken, csrf), 200)
}

func TestAuthAccessExpiryLogoutAndClientRevocation(t *testing.T) {
	server := newTestAPIServer(t)
	clock := authTestClock(t, server)
	router := authTestRouter(t, server)
	first := authTestCredentials(t, server, auth.Playback)
	other := authTestCredentials(t, server, auth.Playback)
	for _, token := range []string{"unknown-synthetic-secret", first.Client.ID, first.RefreshToken} {
		response := authTestRequest(router, "GET", "/api/songs", "", authTestBearer(token))
		authTestStatus(t, response, 401)
		authTestNoCredentials(t, response, token)
	}
	for _, method := range []string{"GET", "DELETE"} {
		path := "/api/songs"
		if method == "DELETE" {
			path = "/api/auth/session"
		}
		authTestStatus(t, authTestRequest(router, method, path, "", authTestCookie(first.RefreshToken)), 401)
	}
	clock.Add(int64(auth.AccessLifetime/time.Second) - 1)
	authTestStatus(t, authTestRequest(router, "GET", "/api/songs", "", authTestBearer(first.AccessToken)), 200)
	clock.Add(1)
	authTestStatus(t, authTestRequest(router, "GET", "/api/songs", "", authTestBearer(first.AccessToken)), 401)
	csrf := authTestChallenge(t, router, first.RefreshToken)
	response := authTestRotate(router, first.RefreshToken, csrf)
	authTestStatus(t, response, 200)
	var refreshed authResponse
	if err := json.Unmarshal(response.Body.Bytes(), &refreshed); err != nil {
		t.Fatal(err)
	}
	newCookie := response.Result().Cookies()[0]
	// Restore the auth store as after restart: persisted credentials still work.
	store, err := auth.NewStore(context.Background(), server.db, server.now, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server.auth = store
	authTestStatus(t, authTestRequest(router, "GET", "/api/songs", "", authTestBearer(refreshed.AccessToken)), 200)
	logout := authTestRequest(router, "DELETE", "/api/auth/session", "", authTestBearer(refreshed.AccessToken))
	authTestStatus(t, logout, 204)
	authTestNoCredentials(t, logout)
	authTestStatus(t, authTestRequest(router, "GET", "/api/songs", "", authTestBearer(refreshed.AccessToken)), 401)
	authTestStatus(t, authTestRequest(router, "GET", "/api/auth/refresh", "", authTestCookie(newCookie.Value)), 401)
	// Other registration is unaffected by logout, even though its access expired.
	otherCSRF := authTestChallenge(t, router, other.RefreshToken)
	otherResponse := authTestRotate(router, other.RefreshToken, otherCSRF)
	authTestStatus(t, otherResponse, 200)
	var otherIssued authResponse
	if err := json.Unmarshal(otherResponse.Body.Bytes(), &otherIssued); err != nil {
		t.Fatal(err)
	}
	if err := server.auth.RevokeClient(context.Background(), other.Client.ID); err != nil {
		t.Fatal(err)
	}
	authTestStatus(t, authTestRequest(router, "GET", "/api/songs", "", authTestBearer(otherIssued.AccessToken)), 401)
	authTestStatus(t, authTestRequest(router, "GET", "/api/auth/refresh", "", authTestCookie(otherResponse.Result().Cookies()[0].Value)), 401)
}

func TestAuthChallengeDoesNotExtendIdleSession(t *testing.T) {
	server := newTestAPIServer(t)
	clock := authTestClock(t, server)
	router := authTestRouter(t, server)
	credentials := authTestCredentials(t, server, auth.Playback)
	clock.Add(int64(auth.IdleLifetime/time.Second) - 1)
	authTestChallenge(t, router, credentials.RefreshToken)
	clock.Add(1)
	response := authTestRequest(router, "GET", "/api/auth/refresh", "", authTestCookie(credentials.RefreshToken))
	authTestStatus(t, response, 401)
	authTestNoCredentials(t, response)
}

func TestAuthRefreshHTTPFixedMinuteLimit(t *testing.T) {
	server := newTestAPIServer(t)
	clock := authTestClock(t, server)
	router := authTestRouter(t, server)
	credentials := authTestCredentials(t, server, auth.Playback)
	refresh := credentials.RefreshToken
	for range 12 {
		csrf := authTestChallenge(t, router, refresh)
		response := authTestRotate(router, refresh, csrf)
		authTestStatus(t, response, 200)
		refresh = response.Result().Cookies()[0].Value
	}
	csrf := authTestChallenge(t, router, refresh)
	response := authTestRotate(router, refresh, csrf)
	authTestStatus(t, response, 429)
	authTestNoCredentials(t, response)
	if response.Header().Get("Retry-After") != "60" {
		t.Error("incorrect refresh Retry-After")
	}
	clock.Add(60)
	authTestStatus(t, authTestRotate(router, refresh, csrf), 200)
}

// Explicit inventory keeps new production routes from escaping auth review.
func authTestRouteGrants() map[string]auth.Privileges {
	result := make(map[string]auth.Privileges)
	for _, line := range strings.Split(strings.TrimSpace(`
GET /songs
GET /media/capabilities
GET /stream/:id
HEAD /stream/:id
GET /search
GET /albums
GET /albums/detail/:id
GET /albums/:artist/:album
GET /albums/search
GET /artists
GET /artists/:name
GET /artists/:name/featured-songs
GET /artists/:name/as-producer
GET /artists/:name/as-engineer
GET /artists/:name/as-composer
GET /artists/:name/as-lyricist
GET /artists/:name/credits
GET /artists/search
GET /labels/:name/albums
GET /languages
GET /languages/:lang/songs
GET /artwork/:id
HEAD /artwork/:id
GET /album-artwork
HEAD /album-artwork
GET /album-artwork/:id
HEAD /album-artwork/:id
GET /playlists
GET /playlists/search
GET /playlists/:id
GET /playlists/:id/cover
HEAD /playlists/:id/cover
POST /playlists
PATCH /playlists/:id
PUT /playlists/:id/cover
DELETE /playlists/:id
POST /playlists/:id/items
DELETE /playlists/:id/items/:song_id
PATCH /playlists/:id/reorder
POST /playlists/:id/undo
GET /queues
GET /queues/active
POST /queues
POST /queues/drafts
GET /queues/:id
POST /queues/:id/activate
PATCH /queues/:id
POST /queues/:id/save
DELETE /queues/:id
POST /queues/:id/items
DELETE /queues/:id/items/:entry_id
PATCH /queues/:id/reorder
POST /queues/:id/advance
POST /queues/:id/previous
PATCH /queues/:id/playback-state
GET /lastfm/status
POST /lastfm/now-playing
POST /lastfm/scrobble
GET /songs/bpm
GET /bpm/distribution
POST /play-history
GET /play-history
GET /play-history/recent-songs
GET /play-history/recent-albums
`), "\n") {
		result[line] = auth.Playback
	}
	result["GET /browse"] = auth.Directories
	for _, route := range []string{"PATCH /songs/:id/bpm", "POST /songs/:id/bpm/analyze", "POST /scan", "POST /bpm/analyze", "GET /bpm/status", "GET /jobs/:id"} {
		result[route] = auth.Scan
	}
	for _, route := range []string{"GET /settings", "PUT /settings", "GET /settings/:key", "PUT /settings/:key", "DELETE /settings/:key", "GET /lastfm/auth-url", "POST /lastfm/auth", "DELETE /lastfm/auth"} {
		result[route] = auth.Admin
	}
	return result
}

func TestAuthEveryProductionRouteRequiresIndependentGrant(t *testing.T) {
	server := newTestAPIServer(t)
	router := authTestRouter(t, server)
	inventory := authTestRouteGrants()
	credentials := make(map[auth.Privileges]auth.Credentials)
	for _, grant := range []auth.Privileges{auth.Playback, auth.Directories, auth.Scan, auth.Admin} {
		credentials[grant] = authTestCredentials(t, server, grant)
	}
	public := map[string]bool{"GET /server-info": true, "POST /auth/pair": true, "GET /auth/refresh": true, "POST /auth/refresh": true, "DELETE /auth/session": true}
	for _, route := range router.Routes() {
		key := route.Method + " " + strings.TrimPrefix(route.Path, "/api")
		if public[key] {
			delete(public, key)
			continue
		}
		required, found := inventory[key]
		if !found {
			t.Errorf("unreviewed production route %s", key)
			continue
		}
		delete(inventory, key)
		path := route.Path
		for _, param := range []string{":song_id", ":entry_id", ":id", ":artist", ":album", ":name", ":lang", ":key"} {
			path = strings.ReplaceAll(path, param, "synthetic")
		}
		t.Run(key, func(t *testing.T) {
			for _, mutate := range []func(*http.Request){nil, authTestCookie(credentials[auth.Playback].RefreshToken), authTestBearer(credentials[auth.Playback].Client.ID), authTestBearer("unknown-secret")} {
				response := authTestRequest(router, route.Method, path, "", mutate)
				authTestStatus(t, response, 401)
				authTestNoCredentials(t, response)
			}
			for grant, credential := range credentials {
				if grant == required {
					continue
				}
				response := authTestRequest(router, route.Method, path, "", authTestBearer(credential.AccessToken))
				authTestStatus(t, response, 403)
				authTestNoCredentials(t, response)
			}
		})
	}
	if len(inventory) != 0 || len(public) != 0 {
		t.Errorf("expected production routes missing: protected=%v public=%v", inventory, public)
	}
	for _, tc := range []struct {
		grant auth.Privileges
		path  string
	}{{auth.Playback, "/api/songs"}, {auth.Directories, "/api/browse"}, {auth.Scan, "/api/bpm/status"}, {auth.Admin, "/api/settings"}} {
		authTestStatus(t, authTestRequest(router, "GET", tc.path, "", func(r *http.Request) {
			authTestBearer(credentials[tc.grant].AccessToken)(r)
			r.Header.Del("Origin")
			r.Header.Del("X-WMP-CSRF")
		}), 200)
	}
}

func TestAuthNoHTTPIssuanceOrRedirects(t *testing.T) {
	server := newTestAPIServer(t)
	policy, err := httpsecurity.New(httpsecurity.Config{PublicBaseURL: "https://test.example/music/", Transport: "trusted-proxy", TrustedProxies: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	server.httpPolicy = policy
	router := authTestRouter(t, server)
	credentials := authTestCredentials(t, server, auth.Admin)
	for _, path := range []string{"/api/songs", "/api/auth/pair", "/music/api/songs/", "/Music/api/songs", "/music//api/songs", "/music/api/auth/pair/", "/music/api/auth/codes", "/music/api/auth/issue", "/music/api/auth/clients", "/music/api/operator"} {
		for _, method := range []string{"GET", "POST"} {
			response := authTestRequest(router, method, path, `{}`, authTestBearer(credentials.AccessToken))
			authTestStatus(t, response, 404)
			authTestNoCredentials(t, response)
			if response.Header().Get("Location") != "" {
				t.Error("security path mismatch redirected")
			}
		}
	}
	response := authTestRequest(router, "OPTIONS", "/music/api/songs", "", func(r *http.Request) {
		r.Header.Set("Origin", "https://evil.example")
		r.Header.Set("Access-Control-Request-Method", "GET")
	})
	authTestStatus(t, response, 403)
}

func TestAuthHTTPLoggingSuppressesAllRequestSecretsAndPanics(t *testing.T) {
	server := newTestAPIServer(t)
	var logs bytes.Buffer
	server.logger = log.New(&logs, "", 0)
	router := authTestRouter(t, server)
	credentials := authTestCredentials(t, server, auth.Playback)
	code, err := server.auth.IssueCode(context.Background(), auth.Playback)
	if err != nil {
		t.Fatal(err)
	}
	const querySecret = "synthetic-query-secret-never-log"
	const panicSecret = "synthetic-panic-secret-never-log"
	const pathSecret = "synthetic-path-secret-never-log"
	const invalidSecret = "synthetic-invalid-bearer-never-log"
	body := authTestPairBody(t, server.auth.InstanceID(), code.Code)
	pair := authTestRequest(router, "POST", "/api/auth/pair", body, nil)
	authTestStatus(t, pair, 201)
	cookies := pair.Result().Cookies()
	var issued authResponse
	if err := json.Unmarshal(pair.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	authTestStatus(t, authTestRequest(router, "GET", "/api/songs?q="+querySecret, "", authTestBearer(credentials.AccessToken)), 200)
	authTestStatus(t, authTestRequest(router, "GET", "/api/songs?q="+querySecret, "", authTestBearer(invalidSecret)), 401)
	authTestStatus(t, authTestRequest(router, "GET", "/api/auth/refresh?secret="+querySecret, "", authTestCookie(credentials.RefreshToken)), 400)
	authTestStatus(t, authTestRequest(router, "POST", "/api/auth/pair", body, nil), 401)
	authTestStatus(t, authTestRequest(router, "GET", "/api/not-found/"+pathSecret, "", nil), 404)
	router.GET("/api/security-test-panic", func(c *gin.Context) { panic(panicSecret) })
	response := authTestRequest(router, "GET", "/api/security-test-panic?q="+querySecret, panicSecret, func(r *http.Request) {
		authTestBearer(credentials.AccessToken)(r)
		authTestCookie(credentials.RefreshToken)(r)
	})
	authTestStatus(t, response, 500)
	authTestNoCredentials(t, response, panicSecret, credentials.AccessToken, credentials.RefreshToken)
	for _, secret := range []string{querySecret, panicSecret, pathSecret, invalidSecret, credentials.AccessToken, credentials.RefreshToken, code.Code, issued.AccessToken, cookies[0].Value} {
		if strings.Contains(logs.String(), secret) {
			t.Error("HTTP logger leaked a synthetic secret")
		}
	}
	for _, expected := range []string{"HTTP method=GET route=/api/songs status=200", "status=401", "status=400", "status=404", "status=500", "request details suppressed"} {
		if !strings.Contains(logs.String(), expected) {
			t.Errorf("missing safe log marker %q", expected)
		}
	}
}

func TestAuthConcurrentPairConsumesExactlyOnce(t *testing.T) {
	server := newTestAPIServer(t)
	router := authTestRouter(t, server)
	code, err := server.auth.IssueCode(context.Background(), auth.Playback)
	if err != nil {
		t.Fatal(err)
	}
	body := authTestPairBody(t, server.auth.InstanceID(), code.Code)
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 6)
	for range 6 {
		go func() { <-start; responses <- authTestRequest(router, "POST", "/api/auth/pair", body, nil) }()
	}
	close(start)
	created := 0
	for range 6 {
		response := <-responses
		if response.Code == 201 {
			created++
			continue
		}
		authTestStatus(t, response, 401)
		authTestNoCredentials(t, response)
	}
	if created != 1 {
		t.Fatalf("concurrent pair successes=%d, want 1", created)
	}
	clients, err := server.auth.ListClients(context.Background())
	if err != nil || len(clients) != 1 {
		t.Fatalf("concurrent registrations=%d: %v", len(clients), err)
	}
}

func TestAuthAuthorizationHeaderMustBeSingleBearer(t *testing.T) {
	server := newTestAPIServer(t)
	router := authTestRouter(t, server)
	credentials := authTestCredentials(t, server, auth.Playback)
	for index, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("Authorization", "Basic "+credentials.AccessToken) },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer  "+credentials.AccessToken) },
		func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+credentials.AccessToken+", Bearer "+credentials.AccessToken)
		},
		func(r *http.Request) {
			authTestBearer(credentials.AccessToken)(r)
			r.Header.Add("Authorization", "Bearer "+credentials.AccessToken)
		},
		func(r *http.Request) {
			authTestBearer(credentials.AccessToken)(r)
			r.Header["authorization"] = []string{"Bearer " + credentials.AccessToken}
		},
		func(r *http.Request) { r.URL.RawQuery = "access_token=" + credentials.AccessToken },
	} {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			response := authTestRequest(router, "GET", "/api/songs", "", mutate)
			authTestStatus(t, response, 401)
			authTestNoCredentials(t, response, credentials.AccessToken)
		})
	}
}

func TestAuthPairInvalidCodesHaveGenericCredentialFreeErrors(t *testing.T) {
	var generic string
	for _, kind := range []string{"unknown", "wrong-secret", "revoked", "expired", "locked"} {
		t.Run(kind, func(t *testing.T) {
			server := newTestAPIServer(t)
			clock := authTestClock(t, server)
			router := authTestRouter(t, server)
			code, err := server.auth.IssueCode(context.Background(), auth.Playback)
			if err != nil {
				t.Fatal(err)
			}
			submitted := code.Code
			switch kind {
			case "unknown":
				submitted = strings.Repeat("0", 32) + "." + strings.Repeat("A", 22)
			case "wrong-secret":
				submitted = code.ID + "." + strings.Repeat("A", 22)
			case "revoked":
				if err := server.auth.RevokeCode(context.Background(), code.ID); err != nil {
					t.Fatal(err)
				}
			case "expired":
				clock.Add(int64(auth.PairingLifetime / time.Second))
			case "locked":
				for range 5 {
					body := authTestPairBody(t, server.auth.InstanceID(), code.ID+"."+strings.Repeat("A", 22))
					authTestStatus(t, authTestRequest(router, "POST", "/api/auth/pair", body, nil), 401)
				}
			}
			body := authTestPairBody(t, server.auth.InstanceID(), submitted)
			response := authTestRequest(router, "POST", "/api/auth/pair", body, nil)
			authTestStatus(t, response, 401)
			authTestNoCredentials(t, response, submitted, code.Code)
			if generic == "" {
				generic = response.Body.String()
			} else if generic != response.Body.String() {
				t.Error("pairing error reveals unknown/expired/revoked/locked code state")
			}
		})
	}
}

func TestAuthRefreshCookieNeverExtendsAbsoluteDeadline(t *testing.T) {
	server := newTestAPIServer(t)
	clock := authTestClock(t, server)
	router := authTestRouter(t, server)
	credentials := authTestCredentials(t, server, auth.Playback)
	refresh := credentials.RefreshToken
	for range 4 {
		clock.Add(int64(6 * 24 * time.Hour / time.Second))
		csrf := authTestChallenge(t, router, refresh)
		response := authTestRotate(router, refresh, csrf)
		authTestStatus(t, response, 200)
		refresh = response.Result().Cookies()[0].Value
	}
	clock.Add(int64(5 * 24 * time.Hour / time.Second))
	csrf := authTestChallenge(t, router, refresh)
	response := authTestRotate(router, refresh, csrf)
	authTestStatus(t, response, 200)
	cookie := response.Result().Cookies()[0]
	if cookie.MaxAge != int(24*time.Hour/time.Second) || !cookie.Expires.Equal(credentials.SessionExpiresAt) {
		t.Error("late refresh cookie exceeded the absolute session deadline")
	}
	var issued authResponse
	if err := json.Unmarshal(response.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	if !issued.SessionExpiresAt.Equal(credentials.SessionExpiresAt) || !slices.Equal(issued.Client.Privileges, credentials.Client.Privileges.Names()) {
		t.Error("rotation extended absolute lifetime or changed client grants")
	}
	csrf = authTestChallenge(t, router, cookie.Value)
	clock.Add(int64(24 * time.Hour / time.Second))
	expired := authTestRotate(router, cookie.Value, csrf)
	authTestStatus(t, expired, 401)
	authTestNoCredentials(t, expired)
}
