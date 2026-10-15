package api

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"web-music-player/internal/auth"

	"github.com/gin-gonic/gin"
)

const refreshCookieName = "__Secure-wmp_refresh"

func singleHeader(headers http.Header, name string) (string, bool) {
	present := false
	value := ""
	for key, values := range headers {
		if strings.EqualFold(key, name) {
			if present || len(values) != 1 {
				return "", false
			}
			present, value = true, values[0]
		}
	}
	return value, present
}

func headerPresent(headers http.Header, name string) bool {
	for key := range headers {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

// net/http.ServeContent deliberately removes cache headers on some error
// paths (notably 416). Reapply the authentication response policy at commit,
// rather than relying on a header set before the media handler runs.
type privateResponseWriter struct{ gin.ResponseWriter }

func (w privateResponseWriter) protect() {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}
func (w privateResponseWriter) WriteHeader(status int) {
	w.protect()
	w.ResponseWriter.WriteHeader(status)
}
func (w privateResponseWriter) WriteHeaderNow() { w.protect(); w.ResponseWriter.WriteHeaderNow() }
func (w privateResponseWriter) Write(data []byte) (int, error) {
	w.protect()
	return w.ResponseWriter.Write(data)
}
func (w privateResponseWriter) WriteString(data string) (int, error) {
	w.protect()
	return w.ResponseWriter.WriteString(data)
}
func (w privateResponseWriter) Flush() { w.protect(); w.ResponseWriter.Flush() }

func (s *Server) enforceHTTPPolicy() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Writer = privateResponseWriter{ResponseWriter: c.Writer}
		c.Header("Cache-Control", "no-store")
		c.Header("Referrer-Policy", "no-referrer")
		if _, err := s.httpPolicy.CheckRequest(c.Request); err != nil {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "request violates deployment policy"})
			return
		}
		c.Next()
	}
}

// Deliberately omit raw URLs/paths, query strings, bodies, headers and panic
// values. Even rejected credentials must not become ordinary log contents.
func (s *Server) safeLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		s.logger.Printf("HTTP method=%s route=%s status=%d", c.Request.Method, c.FullPath(), c.Writer.Status())
	}
}

func (s *Server) recoverRequest() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if recover() != nil {
				s.logger.Print("HTTP handler panic; request details suppressed")
				c.Header("Cache-Control", "no-store")
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "request failed"})
			}
		}()
		c.Next()
	}
}

func (s *Server) accessPrincipal(c *gin.Context) (auth.Principal, bool) {
	header, present := singleHeader(c.Request.Header, "Authorization")
	if !present || len(header) < 8 || !strings.EqualFold(header[:7], "Bearer ") {
		s.authError(c, auth.ErrInvalidCredential)
		return auth.Principal{}, false
	}
	principal, err := s.auth.Authenticate(c.Request.Context(), header[7:])
	if err != nil {
		s.authError(c, err)
		return auth.Principal{}, false
	}
	return principal, true
}

func (s *Server) authorize(privilege auth.Privileges) gin.HandlerFunc {
	return func(c *gin.Context) {
		principal, ok := s.accessPrincipal(c)
		if !ok {
			return
		}
		if !principal.Client.Privileges.Includes(privilege) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "client privilege required"})
			return
		}
		c.Next()
	}
}

func (s *Server) authError(c *gin.Context, err error) {
	status, message := http.StatusInternalServerError, "authentication unavailable"
	switch {
	case errors.Is(err, auth.ErrInvalidInput):
		status, message = http.StatusBadRequest, "invalid authentication request"
	case errors.Is(err, auth.ErrInvalidCredential):
		status, message = http.StatusUnauthorized, "invalid or expired credential"
		c.Header("WWW-Authenticate", `Bearer realm="web-music-player"`)
	case errors.Is(err, auth.ErrRefreshConflict):
		status, message = http.StatusConflict, "refresh already rotated; obtain a fresh CSRF challenge"
	case errors.Is(err, auth.ErrRateLimited):
		status, message = http.StatusTooManyRequests, "authentication rate limit exceeded"
		c.Header("Retry-After", strconv.FormatInt(60-s.now().Unix()%60, 10))
	default:
		s.logger.Print("authentication operation failed; request details suppressed")
	}
	c.AbortWithStatusJSON(status, gin.H{"error": message})
}

// Pairing is login-CSRF protected, not an open registration endpoint. A code
// authorizes only its persisted grants; there are no grants in this request.
func (s *Server) browserAuthRequest(c *gin.Context, requireOrigin bool) bool {
	csrf, ok := singleHeader(c.Request.Header, "X-WMP-CSRF")
	origin, originOK := singleHeader(c.Request.Header, "Origin")
	if !ok || csrf != "1" || requireOrigin && (!originOK || origin != s.httpPolicy.Origin()) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "same-origin CSRF protection required"})
		return false
	}
	if c.Request.URL.RawQuery != "" || c.Request.URL.ForceQuery || headerPresent(c.Request.Header, "Authorization") {
		s.authError(c, auth.ErrInvalidInput)
		return false
	}
	count := 0
	for _, cookie := range c.Request.Cookies() {
		if cookie.Name == refreshCookieName {
			count++
		}
	}
	if count > 1 {
		s.authError(c, auth.ErrInvalidInput)
		return false
	}
	return true
}

type pairingRequest struct {
	InstanceID string `json:"instance_id"`
	Code       string `json:"code"`
	ClientName string `json:"client_name"`
}

// Struct decoding alone accepts duplicate and case-aliased JSON members.
// Reject ambiguous envelopes before consuming an operator's single-use code.
func decodePairingRequest(body io.Reader) (pairingRequest, error) {
	decoder := json.NewDecoder(body)
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return pairingRequest{}, auth.ErrInvalidInput
	}
	var request pairingRequest
	seen := 0
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return pairingRequest{}, auth.ErrInvalidInput
		}
		var value *string
		if err := decoder.Decode(&value); err != nil || value == nil {
			return pairingRequest{}, auth.ErrInvalidInput
		}
		bit := 0
		switch key {
		case "instance_id":
			bit, request.InstanceID = 1, *value
		case "code":
			bit, request.Code = 2, *value
		case "client_name":
			bit, request.ClientName = 4, *value
		default:
			return pairingRequest{}, auth.ErrInvalidInput
		}
		if seen&bit != 0 {
			return pairingRequest{}, auth.ErrInvalidInput
		}
		seen |= bit
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') || seen != 7 {
		return pairingRequest{}, auth.ErrInvalidInput
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return pairingRequest{}, auth.ErrInvalidInput
	}
	return request, nil
}

type clientResponse struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Privileges []string `json:"privileges"`
}

type authResponse struct {
	InstanceID       string         `json:"instance_id"`
	Client           clientResponse `json:"client"`
	AccessToken      string         `json:"access_token"`
	TokenType        string         `json:"token_type"`
	ExpiresAt        time.Time      `json:"expires_at"`
	SessionExpiresAt time.Time      `json:"session_expires_at"`
}

func (s *Server) pairClient(c *gin.Context) {
	source, err := s.httpPolicy.CheckRequest(c.Request)
	if err != nil {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if retry, ok := s.pairingLimiter.allow(source, s.now()); !ok {
		c.Header("Retry-After", strconv.Itoa(retry))
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "authentication rate limit exceeded"})
		return
	}
	if !s.browserAuthRequest(c, true) {
		return
	}
	contentType, present := singleHeader(c.Request.Header, "Content-Type")
	mediaType, _, err := mime.ParseMediaType(contentType)
	if !present || err != nil || mediaType != "application/json" {
		s.authError(c, auth.ErrInvalidInput)
		return
	}
	request, err := decodePairingRequest(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	if err != nil {
		s.authError(c, auth.ErrInvalidInput)
		return
	}
	credentials, err := s.auth.Redeem(c.Request.Context(), request.InstanceID, request.Code, request.ClientName)
	if err != nil {
		s.authError(c, err)
		return
	}
	s.sendCredentials(c, http.StatusCreated, credentials)
}

func (s *Server) refreshCookie(c *gin.Context) (string, bool) {
	cookie, err := c.Request.Cookie(refreshCookieName)
	if err != nil {
		s.authError(c, auth.ErrInvalidCredential)
		return "", false
	}
	return cookie.Value, true
}

func (s *Server) refreshChallenge(c *gin.Context) {
	if !s.browserAuthRequest(c, false) {
		return
	}
	token, ok := s.refreshCookie(c)
	if !ok {
		return
	}
	csrf, err := s.auth.RefreshCSRF(c.Request.Context(), token)
	if err != nil {
		s.authError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"instance_id": s.auth.InstanceID(), "csrf_token": csrf})
}

func (s *Server) refreshSession(c *gin.Context) {
	if !s.browserAuthRequest(c, true) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1))
	if err != nil || len(body) != 0 {
		s.authError(c, auth.ErrInvalidInput)
		return
	}
	token, ok := s.refreshCookie(c)
	if !ok {
		return
	}
	csrf, present := singleHeader(c.Request.Header, "X-CSRF-Token")
	if !present || !s.auth.VerifyCSRF(token, csrf) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "invalid CSRF token"})
		return
	}
	credentials, err := s.auth.Refresh(c.Request.Context(), token)
	if err != nil {
		s.authError(c, err)
		return
	}
	s.sendCredentials(c, http.StatusOK, credentials)
}

func (s *Server) sendCredentials(c *gin.Context, status int, credentials auth.Credentials) {
	maxAge := int(credentials.RefreshExpiresAt.Sub(s.now()) / time.Second)
	if maxAge <= 0 {
		s.authError(c, errors.New("refresh response deadline elapsed"))
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: refreshCookieName, Value: credentials.RefreshToken,
		Path: s.httpPolicy.CookiePath(), Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		MaxAge: maxAge, Expires: credentials.RefreshExpiresAt})
	c.JSON(status, authResponse{InstanceID: s.auth.InstanceID(),
		Client:      clientResponse{ID: credentials.Client.ID, Name: credentials.Client.Name, Privileges: credentials.Client.Privileges.Names()},
		AccessToken: credentials.AccessToken, TokenType: "Bearer", ExpiresAt: credentials.AccessExpiresAt, SessionExpiresAt: credentials.SessionExpiresAt})
}

func (s *Server) revokeSession(c *gin.Context) {
	principal, ok := s.accessPrincipal(c)
	if !ok {
		return
	}
	if err := s.auth.RevokeSession(c.Request.Context(), principal); err != nil {
		s.authError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
