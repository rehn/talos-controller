package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

// The pod shell is a WebSocket, so the middleware wrapping every response
// must still let the handler hijack the connection.
func TestMiddlewareAllowsWebSocketUpgrade(t *testing.T) {
	h := logRequests(securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := execUpgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()

		_ = ws.WriteMessage(websocket.TextMessage, []byte("hi"))
	})))

	srv := httptest.NewServer(h)
	defer srv.Close()

	ws, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}

		t.Fatalf("upgrade failed (status %d): %v", code, err)
	}
	defer ws.Close()

	if _, msg, err := ws.ReadMessage(); err != nil || string(msg) != "hi" {
		t.Fatalf("got %q, %v", msg, err)
	}
}
