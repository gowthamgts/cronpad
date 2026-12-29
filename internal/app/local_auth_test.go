package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gowthamgts/cronpad/internal/config"
)

func TestLocalPasswordAuthLifecycle(t *testing.T) {
	f := newFixtureWith(t, func(c *config.Config) {
		c.Auth.DevLogin = false
		c.Auth.Password.Enabled = true
		c.Auth.AllowSignup = false
	})

	// First user registers on an empty server.
	w := f.request("POST", "/auth/password/register", `{"email":"admin@example.com","password":"correct-horse-battery","name":"Admin"}`, nil, nil, 204)
	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie")
	}

	// Second user is blocked when allow_signup is false.
	f.request("POST", "/auth/password/register", `{"email":"second@example.com","password":"correct-horse-battery"}`, nil, nil, 403)

	// Duplicate email returns 409.
	f.request("POST", "/auth/password/register", `{"email":"admin@example.com","password":"correct-horse-battery"}`, nil, nil, 409)

	// Wrong password fails with 401.
	f.request("POST", "/auth/password/login", `{"email":"admin@example.com","password":"wrong-password-123"}`, nil, nil, 401)

	// Correct password succeeds with 204 and can access /api/v1/me.
	login := f.request("POST", "/auth/password/login", `{"email":"admin@example.com","password":"correct-horse-battery"}`, nil, nil, 204)
	me := f.request("GET", "/api/v1/me", "", nil, login.Result().Cookies(), 200)
	if !strings.Contains(me.Body.String(), "admin@example.com") {
		t.Fatalf("unexpected /me body: %s", me.Body.String())
	}
}

func TestReverseProxyAuthTrustAndSession(t *testing.T) {
	f := newFixtureWith(t, func(c *config.Config) {
		c.Auth.DevLogin = false
		c.Auth.Proxy.Enabled = true
		c.Auth.Proxy.EmailHeader = "Remote-Email"
		c.Auth.Proxy.NameHeader = "Remote-Name"
		c.Server.TrustedProxies = []string{"10.0.0.0/8"}
	})

	// Untrusted peer is rejected even if headers are present.
	untrustedReq := httptest.NewRequestWithContext(t.Context(), "GET", "/auth/proxy/login", nil)
	untrustedReq.RemoteAddr = "203.0.113.5:12345"
	untrustedReq.Header.Set("Remote-Email", "spoof@example.com")
	untrustedRes := httptest.NewRecorder()
	f.a.Handler.ServeHTTP(untrustedRes, untrustedReq)
	if untrustedRes.Code != http.StatusForbidden {
		t.Fatalf("expected 403 from untrusted peer, got %d: %s", untrustedRes.Code, untrustedRes.Body.String())
	}

	// Trusted proxy peer creates the first account and establishes a session.
	trustedReq := httptest.NewRequestWithContext(t.Context(), "GET", "/auth/proxy/login", nil)
	trustedReq.RemoteAddr = "10.1.2.3:45678"
	trustedReq.Header.Set("Remote-Email", "ops@example.com")
	trustedReq.Header.Set("Remote-Name", "Ops User")
	trustedRes := httptest.NewRecorder()
	f.a.Handler.ServeHTTP(trustedRes, trustedReq)
	if trustedRes.Code != http.StatusFound || trustedRes.Header().Get("Location") != "/" {
		t.Fatalf("expected 302 redirect to /, got %d %q: %s", trustedRes.Code, trustedRes.Header().Get("Location"), trustedRes.Body.String())
	}
	me := f.request("GET", "/api/v1/me", "", nil, trustedRes.Result().Cookies(), 200)
	if !strings.Contains(me.Body.String(), "ops@example.com") {
		t.Fatalf("unexpected /me body: %s", me.Body.String())
	}
}
