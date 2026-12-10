package kvm

// Fork only, for the move of the fork's own clients to API tokens: the device
// password keeps working where it did before tokens. Remove this file, its
// test and the lines marked "fork:" once no client uses the password.

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/jetkvm/kvm/internal/native"
	"golang.org/x/crypto/bcrypt"
)

// apiPasswordCaller returns the caller of a request with HTTP Basic auth and
// the device password, or nil when the request has no Basic auth. The caller
// has the Admin role; the username names it.
func apiPasswordCaller(c *gin.Context) (*APIToken, *apiError) {
	user, password, ok := c.Request.BasicAuth()
	if !ok {
		return nil, nil
	}
	if config.LocalAuthMode != "noPassword" {
		ip := c.ClientIP()
		if allowed, retryAfter := passwordRateLimiter.IsAllowed(ip); !allowed {
			c.Header("Retry-After", fmt.Sprintf("%d", retryAfter))
			return nil, &apiError{Status: http.StatusTooManyRequests, Code: apiErrUnauthorized, Message: "Too many failed attempts. Please try again later."}
		}
		if !apiPasswordOK(password) {
			passwordRateLimiter.RecordFailure(ip)
			return nil, &apiError{Status: http.StatusUnauthorized, Code: apiErrUnauthorized, Message: "Invalid password"}
		}
		passwordRateLimiter.RecordSuccess(ip)
	}
	name := strings.TrimSpace(user)
	if name == "" {
		name = "API password"
	}
	return &APIToken{ID: "password", Name: name, Role: APIRoleAdmin}, nil
}

// authenticateAPICaller takes the device password (Basic) or an API token (Bearer).
func authenticateAPICaller(c *gin.Context) (*APIToken, *apiError) {
	if token, apiErr := apiPasswordCaller(c); token != nil || apiErr != nil {
		return token, apiErr
	}
	return authenticateAPIToken(c.GetHeader("Authorization"))
}

// A bcrypt check takes most of a second on the device, so a verified password
// is remembered as a digest until the stored hash changes.
var apiAuthCache struct {
	sync.Mutex
	hash   string
	digest [sha256.Size]byte
}

func apiPasswordOK(password string) bool {
	hash := config.HashedPassword
	if hash == "" {
		return false
	}
	digest := sha256.Sum256([]byte(password))
	apiAuthCache.Lock()
	hit := apiAuthCache.hash == hash && subtle.ConstantTimeCompare(digest[:], apiAuthCache.digest[:]) == 1
	apiAuthCache.Unlock()
	if hit {
		return true
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return false
	}
	apiAuthCache.Lock()
	apiAuthCache.hash, apiAuthCache.digest = hash, digest
	apiAuthCache.Unlock()
	return true
}

const signalingAPIPasswordKey = "signalingAPIPassword"

// forkSignalingAuthMiddleware also takes the device password in Basic auth, as
// a full session like a login (as before tokens), so a client never logs in
// and never replaces the browser's login. Otherwise: cookie or token viewer.
func forkSignalingAuthMiddleware() gin.HandlerFunc {
	upstream := signalingAuthMiddleware()
	return func(c *gin.Context) {
		_, password, basic := c.Request.BasicAuth()
		if !basic || config.LocalAuthMode == "noPassword" {
			upstream(c)
			return
		}
		if _, apiErr := apiPasswordCaller(c); apiErr != nil {
			c.AbortWithStatusJSON(apiErr.Status, gin.H{"error": apiErr.Message})
			return
		}
		c.Set(signalingAPIPasswordKey, password)
		c.Next()
	}
}

// passwordStillAuthorized re-checks a signaling connection that came in with
// the device password.
func passwordStillAuthorized(c *gin.Context) (func() bool, bool) {
	password, ok := c.Get(signalingAPIPasswordKey)
	if !ok {
		return nil, false
	}
	return func() bool { return config.LocalAuthMode != "password" || apiPasswordOK(password.(string)) }, true
}

// rpcGetSessionActive says whether a viewer holds the device's one WebRTC
// session, so a client that stepped back knows when that viewer left.
func rpcGetSessionActive() (bool, error) {
	sessionSwitchMu.Lock()
	defer sessionSwitchMu.Unlock()
	return currentSession != nil, nil
}

// captureWholeScreen is replaced in tests, which have no capture.
var captureWholeScreen = func() (*native.Snapshot, error) {
	return captureScreenshot(native.SnapshotOptions{MaxWidth: screenshotFullWidth, MaxHeight: screenshotFullHeight})
}

// handleScreenshotJPEG serves /screenshot.jpg: the whole screen at the capture
// size, for a logged-in tab or a script with the device password.
func handleScreenshotJPEG(c *gin.Context) {
	if config.LocalAuthMode != "noPassword" && checkLocalAuthCookie(c) != localAuthCookieValid {
		token, apiErr := apiPasswordCaller(c)
		if apiErr != nil {
			c.AbortWithStatusJSON(apiErr.Status, gin.H{"error": apiErr.Message})
			return
		}
		if token == nil {
			c.Header("WWW-Authenticate", `Basic realm="JetKVM"`)
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Log in, or send the device password with HTTP Basic auth"})
			return
		}
	}
	snapshot, err := captureWholeScreen()
	if err != nil {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "image/jpeg", snapshot.JPEG)
}
