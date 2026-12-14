package live

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func newFingerprintLiveHandler(t *testing.T, mode, upstream string) (*httptest.Server, *Handler) {
	t.Helper()
	cfg := &config.Config{SDKConfig: config.SDKConfig{ProxyURL: "direct"}}
	manager := auth.NewManager(nil, nil, nil)
	manager.SetConfig(cfg)
	manager.RegisterExecutor(runtimeexecutor.NewCodexExecutor(cfg))
	registerCredential(t, manager, &auth.Auth{
		ID: "fingerprint-live-oauth", Provider: "codex", Status: auth.StatusActive,
		Metadata: map[string]any{
			"access_token": "synthetic-live-token", "account_id": "synthetic-live-account",
			"codex_fingerprint": map[string]any{"mode": mode, "seed": "00112233-4455-4677-8899-aabbccddeeff", "algorithm_version": 1},
		},
	})
	handler := NewHandler(manager, cfg)
	handler.sidebandAPIBaseURL = upstream + "/v1"
	handler.sessions.put("call-fingerprint", liveSession{authID: "fingerprint-live-oauth", model: defaultLiveModel})
	t.Cleanup(func() { handler.sessions.closeAll("test_completed") })
	router := gin.New()
	router.GET("/v1/realtime", handler.HandleRealtimeWebsocket)
	router.GET("/v1/live/:call_id", handler.HandleSideband)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server, handler
}

func TestCodexFingerprintLiveAndSidebandKeepFrameContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"off", "device", "session", "full"} {
		for _, endpoint := range []string{"/v1/realtime?model=gpt-realtime", "/v1/live/call-fingerprint"} {
			t.Run(mode+endpoint, func(t *testing.T) {
				state := "issued-live-" + t.Name()
				requests := make(chan http.Header, 1)
				messages := make(chan string, 1)
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					requests <- req.Header.Clone()
					conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, req, http.Header{"X-Codex-Turn-State": {state}})
					if errUpgrade != nil {
						t.Errorf("upgrade upstream: %v", errUpgrade)
						return
					}
					defer func() { _ = conn.Close() }()
					kind, payload, errRead := conn.ReadMessage()
					if errRead != nil {
						t.Errorf("upstream read: %v", errRead)
						return
					}
					messages <- string(payload)
					if errWrite := conn.WriteMessage(kind, payload); errWrite != nil {
						t.Errorf("upstream write: %v", errWrite)
					}
				}))
				defer upstream.Close()
				server, _ := newFingerprintLiveHandler(t, mode, "ws"+strings.TrimPrefix(upstream.URL, "http"))
				conn, response, errDial := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http")+endpoint, nil)
				if response != nil && response.Body != nil {
					defer func() { _ = response.Body.Close() }()
				}
				if errDial != nil {
					t.Fatal(errDial)
				}
				defer func() { _ = conn.Close() }()
				const message = `{"type":"session.update","session":{"instructions":"keep original","metadata":{"thread_id":"business-value"}}}`
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(message)); errWrite != nil {
					t.Fatal(errWrite)
				}
				_, echoed, errRead := conn.ReadMessage()
				if errRead != nil || string(echoed) != message || <-messages != message {
					t.Fatalf("Realtime frame mutated: %s err=%v", echoed, errRead)
				}
				headers := <-requests
				// The actual successful live/sideband dial must register the
				// issuer even though these endpoints relay opaque frames.
				guardContext := helps.WithCodexFingerprintSnapshot(t.Context(), &helps.CodexFingerprintSnapshot{Mode: config.CodexFingerprintFull})
				foreign := &auth.Auth{Provider: "codex", Metadata: map[string]any{"access_token": "other-token", "account_id": "another-live-account"}}
				echo := http.Header{"X-Codex-Turn-State": {state}}
				helps.GuardCodexFingerprintTurnState(guardContext, foreign, echo)
				if (echo.Get("X-Codex-Turn-State") == "") != (mode != "off") {
					t.Fatal("successful live/sideband handshake used the wrong issuance gate")
				}
				if headers.Get("Authorization") != "Bearer synthetic-live-token" {
					t.Fatal("selected OAuth credential not used")
				}
				if mode == "off" {
					if headers.Get("X-Codex-Installation-Id") != "" {
						t.Fatal("off injected a permanent device identity")
					}
				} else {
					if headers.Get("X-Codex-Installation-Id") != "d9c1eacc-e00a-4821-ae5c-b78a9d507a30" || headers.Get("User-Agent") != helps.CodexFingerprintUserAgent || headers.Get("Version") != "0.154.0" || headers.Get("Originator") != "codex-tui" {
						t.Fatalf("live client profile omitted: %v", headers)
					}
					if mode != "device" && headers.Get("Session-Id") != "a3b43e73-2622-46b6-8d74-90ac02051540" {
						t.Fatal("live handshake session identity omitted")
					}
				}
			})
		}
	}
}

// The receiver intentionally terminates after the raw ClientHello. This checks
// the live public routing path's actual WSS profile selection; successful
// certificate-verified WSS and proxy handshakes are tested by the shared adapter.
func TestCodexFingerprintLiveAndSidebandWSSWireProfile(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var baseline []byte
	for _, mode := range []string{"off", "device", "session", "full"} {
		for _, endpoint := range []string{"/v1/realtime?model=gpt-realtime", "/v1/live/call-fingerprint"} {
			t.Run(mode+endpoint, func(t *testing.T) {
				listener, errListen := net.Listen("tcp", "127.0.0.1:0")
				if errListen != nil {
					t.Fatal(errListen)
				}
				defer func() { _ = listener.Close() }()
				captured := make(chan []byte, 1)
				go func() {
					conn, errAccept := listener.Accept()
					if errAccept != nil {
						return
					}
					defer func() { _ = conn.Close() }()
					var header [5]byte
					if _, errRead := io.ReadFull(conn, header[:]); errRead != nil {
						return
					}
					body := make([]byte, int(binary.BigEndian.Uint16(header[3:])))
					if _, errRead := io.ReadFull(conn, body); errRead != nil {
						return
					}
					captured <- append(header[:], body...)
				}()
				server, _ := newFingerprintLiveHandler(t, mode, "wss://"+listener.Addr().String())
				conn, response, errDial := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http")+endpoint, nil)
				if conn != nil {
					_ = conn.Close()
				}
				if response != nil && response.Body != nil {
					_ = response.Body.Close()
				}
				if errDial == nil || response == nil || response.StatusCode != http.StatusBadGateway {
					t.Fatalf("expected receiver handshake failure, got response=%v err=%v", response, errDial)
				}
				select {
				case hello := <-captured:
					if len(hello) < 45 || hello[0] != 22 || hello[5] != 1 {
						t.Fatal("receiver did not capture ClientHello")
					}
					body := hello[9:]
					offset := 35 + int(body[34])
					size := int(binary.BigEndian.Uint16(body[offset:]))
					ciphers := body[offset+2 : offset+2+size]
					if baseline == nil {
						baseline = ciphers
					} else if !bytes.Equal(ciphers, baseline) {
						t.Fatalf("live WSS mode=%s changed cipher suites", mode)
					}
				default:
					t.Fatal("live public handler never reached the WSS receiver")
				}
			})
		}
	}
}
