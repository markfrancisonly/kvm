package kvm

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jetkvm/kvm/internal/native"

	"golang.org/x/crypto/bcrypt"
)

func basicAuth(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

func setupPasswordAPITest(t *testing.T) *apiAccessTest {
	t.Helper()
	at := setupAPIAccessTest(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	config.LocalAuthMode = "password"
	config.HashedPassword = string(hash)
	config.APIAccess.Enabled = false // the password needs no API access switch
	previousLimiter := passwordRateLimiter
	passwordRateLimiter = NewRateLimiter()
	t.Cleanup(func() { passwordRateLimiter = previousLimiter })
	return at
}

func TestAPITakesTheDevicePassword(t *testing.T) {
	at := setupPasswordAPITest(t)

	if got := at.call(basicAuth("jetkvm-mcp", "secret"), "getDeviceID"); got.status != http.StatusOK || got.Result != GetDeviceID() {
		t.Fatalf("right password: got status %d result %v", got.status, got.Result)
	}
	if got := at.call(basicAuth("api", "wrong"), "getDeviceID"); got.status != http.StatusUnauthorized || got.Error.Code != apiErrUnauthorized {
		t.Fatalf("wrong password: got status %d code %d", got.status, got.Error.Code)
	}
	if got := at.call("", "getDeviceID"); got.status == http.StatusOK {
		t.Fatal("no credentials were accepted")
	}

	// The password caller has the Admin role.
	admin := at.stub("testAdmin", RPCHandler{Role: APIRoleAdmin})
	if got := at.call(basicAuth("api", "secret"), "testAdmin"); got.status != http.StatusOK || *admin != 1 {
		t.Fatalf("admin method: got status %d, handler ran %d times", got.status, *admin)
	}
	// Methods for the web UI only stay out of reach.
	webUI := at.stub("testWebUI", RPCHandler{Role: APIRoleWebUI})
	if got := at.call(basicAuth("api", "secret"), "testWebUI"); got.status != http.StatusForbidden || *webUI != 0 {
		t.Fatalf("web UI method: got status %d, handler ran %d times", got.status, *webUI)
	}
}

func TestAPIPasswordLockout(t *testing.T) {
	at := setupPasswordAPITest(t)
	for i := 0; i < maxAttempts; i++ {
		at.call(basicAuth("api", "wrong"), "getDeviceID")
	}
	// Locked out: the right password is refused too until the lockout ends.
	if got := at.call(basicAuth("api", "secret"), "getDeviceID"); got.status != http.StatusTooManyRequests {
		t.Fatalf("after %d wrong passwords: got status %d, want 429", maxAttempts, got.status)
	}
}

func TestAPIPasswordChangeEndsTheCachedPassword(t *testing.T) {
	at := setupPasswordAPITest(t)
	if got := at.call(basicAuth("api", "secret"), "getDeviceID"); got.status != http.StatusOK {
		t.Fatalf("right password: got status %d", got.status)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("other"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	config.HashedPassword = string(hash)
	if got := at.call(basicAuth("api", "secret"), "getDeviceID"); got.status != http.StatusUnauthorized {
		t.Fatalf("old password after a change: got status %d, want 401", got.status)
	}
}

// The signaling route takes the browser's cookie, the device password (a
// full session, as before tokens) or an API token (a viewer).
func TestSignalingTakesCookiePasswordOrToken(t *testing.T) {
	at := setupPasswordAPITest(t)
	config.LocalAuthToken = "cookie-token"
	config.APIAccess.Enabled = true
	view := at.token("view", 0)
	at.router.GET("/signaling-test", forkSignalingAuthMiddleware(), func(c *gin.Context) {
		_, viaPassword := c.Get(signalingAPIPasswordKey)
		_, viaToken := c.Get(signalingViewerKey)
		c.JSON(http.StatusOK, gin.H{"password": viaPassword, "viewer": viaToken})
	})
	cases := []struct {
		name string
		auth func(*http.Request)
		code int
		body string
	}{
		{"nothing", nil, http.StatusUnauthorized, ""},
		{"wrong password", func(q *http.Request) { q.SetBasicAuth("api", "wrong") }, http.StatusUnauthorized, ""},
		{"device password", func(q *http.Request) { q.SetBasicAuth("api", "secret") }, http.StatusOK, `"password":true,"viewer":false`},
		{"login cookie", func(q *http.Request) { q.AddCookie(&http.Cookie{Name: "authToken", Value: "cookie-token"}) }, http.StatusOK, `"password":false,"viewer":false`},
		{"old cookie", func(q *http.Request) { q.AddCookie(&http.Cookie{Name: "authToken", Value: "replaced"}) }, http.StatusUnauthorized, ""},
		{"API token", func(q *http.Request) { q.Header.Set("Authorization", "Bearer "+view) }, http.StatusOK, `"password":false,"viewer":true`},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/signaling-test", nil)
		if tc.auth != nil {
			tc.auth(req)
		}
		rec := httptest.NewRecorder()
		at.router.ServeHTTP(rec, req)
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.body) {
			t.Errorf("%s: status %d body %s, want %d %s", tc.name, rec.Code, rec.Body.String(), tc.code, tc.body)
		}
	}
	if config.LocalAuthToken != "cookie-token" {
		t.Errorf("the login token changed: %q", config.LocalAuthToken)
	}
}

// /screenshot.jpg takes the login cookie or the device password.
func TestScreenshotJPEGAuth(t *testing.T) {
	at := setupPasswordAPITest(t)
	previousCapture := captureWholeScreen
	captureWholeScreen = func() (*native.Snapshot, error) { return &native.Snapshot{JPEG: []byte("jpeg")}, nil }
	t.Cleanup(func() { captureWholeScreen = previousCapture })
	config.LocalAuthToken = "cookie-token"
	cases := []struct {
		name string
		auth func(*http.Request)
		code int
	}{
		{"nothing", nil, http.StatusUnauthorized},
		{"wrong password", func(q *http.Request) { q.SetBasicAuth("api", "wrong") }, http.StatusUnauthorized},
		{"device password", func(q *http.Request) { q.SetBasicAuth("api", "secret") }, http.StatusOK},
		{"login cookie", func(q *http.Request) { q.AddCookie(&http.Cookie{Name: "authToken", Value: "cookie-token"}) }, http.StatusOK},
		{"API token", func(q *http.Request) { q.Header.Set("Authorization", "Bearer "+at.token("view", 0)) }, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/screenshot.jpg", nil)
		if tc.auth != nil {
			tc.auth(req)
		}
		rec := httptest.NewRecorder()
		at.router.ServeHTTP(rec, req)
		if rec.Code != tc.code {
			t.Errorf("%s: status %d body %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.code)
		}
		if tc.code == http.StatusOK && (rec.Body.String() != "jpeg" || rec.Header().Get("Content-Type") != "image/jpeg") {
			t.Errorf("%s: body %q type %q", tc.name, rec.Body.String(), rec.Header().Get("Content-Type"))
		}
	}
}
