package kvm

import "testing"

// The fork's MCP server drives a device through POST /api/rpc (device password
// or API token), the screenshot routes and the signaling route. These are the methods
// and routes it uses; a rebase onto upstream must not lose one silently, and
// none may become a web-UI-only method.
func TestHTTPAPIKeepsWhatTheMCPServerCalls(t *testing.T) {
	for _, method := range []string{
		"getDeviceID", "getVideoState", "reboot", "getUSBState", "getSessionActive", "getLocalVersion",
		"keyboardReport", "absMouseReport", "wheelReport",
		"getKeyboardMacros",
		"getJigglerState", "setJigglerState", "getJigglerConfig", "setJigglerConfig",
		"getEDID", "setEDID",
	} {
		handler, ok := rpcHandlers[method]
		if !ok {
			t.Errorf("JSON-RPC method %q is not in the handler table", method)
			continue
		}
		if !APIRoleAdmin.allows(handler.role()) {
			t.Errorf("JSON-RPC method %q needs the %s role, which the device password does not have", method, handler.role())
		}
	}

	previous := config
	config = &Config{LocalAuthMode: "noPassword"}
	t.Cleanup(func() { config = previous })
	routes := map[string]bool{}
	for _, r := range setupRouter().Routes() {
		routes[r.Method+" "+r.Path] = true
	}
	for _, route := range []string{"POST /api/rpc", "GET /api/screenshot", "GET /screenshot.jpg", "POST /auth/login-local", "GET /webrtc/signaling/client"} {
		if !routes[route] {
			t.Errorf("route %q is not registered", route)
		}
	}
}
