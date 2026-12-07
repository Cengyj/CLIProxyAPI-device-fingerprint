package executor

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/klauspost/compress/zstd"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
	"golang.org/x/net/http2"
)

// Keep TLS verification enabled without altering process-global roots used by
// other tests. The child runs the same binary, including its race instrumentation.
func TestCodexDeviceTransport(t *testing.T) {
	const fixtureEnv = "CLIPROXY_CODEX_DEVICE_TRANSPORT_CERT"
	root := os.Getenv(fixtureEnv)
	if root == "" {
		root = codexDeviceTransportCertificate(t)
		executable, errExecutable := os.Executable()
		if errExecutable != nil {
			t.Fatal(errExecutable)
		}
		command := exec.CommandContext(t.Context(), executable, "-test.run=^TestCodexDeviceTransport$", "-test.count=1")
		if testing.Verbose() {
			command.Args = append(command.Args, "-test.v")
		}
		command.Env = append(os.Environ(), fixtureEnv+"="+root, "GODEBUG="+os.Getenv("GODEBUG")+",x509usefallbackroots=1")
		output, errRun := command.CombinedOutput()
		if errRun != nil {
			t.Fatalf("device transport subprocess: %v\n%s", errRun, output)
		}
		if testing.Verbose() {
			t.Logf("%s", output)
		}
		return
	}

	rootPEM, errRead := os.ReadFile(filepath.Join(root, "cert.pem"))
	if errRead != nil {
		t.Fatal(errRead)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(rootPEM) {
		t.Fatal("synthetic root is invalid")
	}
	x509.SetFallbackRoots(roots)
	certificate, errLoad := tls.LoadX509KeyPair(filepath.Join(root, "cert.pem"), filepath.Join(root, "key.pem"))
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	logger := log.StandardLogger()
	previousOutput := logger.Out
	logger.SetOutput(io.Discard)
	t.Cleanup(func() { logger.SetOutput(previousOutput) })

	t.Run("sequential", func(t *testing.T) {
		for _, h2 := range []bool{false, true} {
			t.Run(fmt.Sprintf("h2=%t", h2), func(t *testing.T) {
				lab := newCodexDeviceTransportLab(t, certificate, h2, true, 1)
				for range 3 {
					lab.requireComplete(lab.call(t.Context(), "normal", "HTTP"))
				}
				wantConnections := int64(3)
				if h2 {
					wantConnections = 1
				}
				if got := lab.accepted.Load(); got != wantConnections {
					t.Fatalf("connections = %d, want %d", got, wantConnections)
				}
				lab.requireSends(3)
				lab.checkReceived()
			})
		}
	})

	t.Run("recovery", func(t *testing.T) {
		for _, h2 := range []bool{false, true} {
			for _, pooled := range []bool{false, true} {
				for _, lane := range []string{"HTTP", "SSE", "Compact"} {
					for _, fault := range []string{
						"normal", "pre-connect-once", "status-503-once", "close-before-headers",
						"close-before-events", "empty-response", "disconnect", "invalid-gzip",
						"h2-refused-once", "h2-unprocessed-goaway-once", "h2-processed-goaway", "h2-cancel",
					} {
						for _, credentials := range []int{1, 2} {
							explicitRefusal := fault == "status-503-once" || fault == "h2-refused-once" || fault == "h2-unprocessed-goaway-once"
							if (!h2 && strings.HasPrefix(fault, "h2-")) || (explicitRefusal && credentials == 1) || (fault == "empty-response" && lane == "Compact") {
								continue
							}
							name := fmt.Sprintf("h2=%t/pooled=%t/%s/%s/credentials=%d", h2, pooled, lane, fault, credentials)
							t.Run(name, func(t *testing.T) {
								lab := newCodexDeviceTransportLab(t, certificate, h2, pooled, credentials)
								lab.failFirstConnect.Store(fault == "pre-connect-once")
								out, errCall := lab.call(t.Context(), fault, lane)
								success := fault == "normal" || fault == "pre-connect-once" || explicitRefusal
								if success {
									lab.requireComplete(out, errCall)
								} else if errCall == nil || codexDeviceTransportComplete(out) {
									t.Fatalf("received request lost its terminal error: err=%v output=%s", errCall, out)
								}
								wantSends := int64(1)
								if explicitRefusal {
									wantSends = 2
								}
								lab.requireSends(wantSends)
								if fault == "pre-connect-once" && lab.connectAttempts.Load() != 2 {
									t.Fatalf("pre-write failure was not retried: CONNECTs = %d", lab.connectAttempts.Load())
								}
								if !success {
									// An uncertain response must not cool an otherwise healthy credential.
									lab.requireComplete(lab.call(t.Context(), "after", lane))
									lab.requireSends(wantSends + 1)
								}
								lab.checkReceived()
							})
						}
					}
				}
			}
		}
	})

	t.Run("continue_policy", func(t *testing.T) {
		for _, lane := range []string{"HTTP", "SSE"} {
			t.Run(lane, func(t *testing.T) {
				lab := newCodexDeviceTransportLab(t, certificate, true, true, 2)
				cfg := *lab.cfg
				cfg.OAuthRequestScopedErrors = map[string][]config.RequestScopedErrorRule{"codex": {
					{Status: http.StatusRequestTimeout, MatchRegexr: []string{".+"}, Action: "continue"},
					{Status: http.StatusBadGateway, MatchRegexr: []string{".+"}, Action: "continue"},
				}}
				lab.manager.SetConfig(&cfg)
				out, errCall := lab.call(t.Context(), "empty-response", lane)
				if errCall == nil || codexDeviceTransportComplete(out) {
					t.Fatalf("empty response lost terminal error: err=%v output=%s", errCall, out)
				}
				auth, _ := lab.manager.GetByID("device-transport-0.json")
				if action, matched := coreauth.MatchRequestScopedErrorAction(auth, errCall, &cfg); !matched || action != "continue" {
					t.Fatalf("continue rule did not exercise the returned error: matched=%t action=%q err=%v", matched, action, errCall)
				}
				lab.requireSends(1)
				lab.requireComplete(lab.call(t.Context(), "after", lane))
				lab.requireSends(2)
				lab.checkReceived()
			})
		}
	})

	t.Run("http1_credential_change_during_handshake", func(t *testing.T) {
		lab := newCodexDeviceTransportLab(t, certificate, false, true, 1)
		lab.requireComplete(lab.call(t.Context(), "warm", "HTTP"))
		gate, seen := make(chan struct{}), make(chan struct{})
		lab.mu.Lock()
		lab.helloGate, lab.helloSeen = gate, seen
		lab.mu.Unlock()
		done := make(chan error, 1)
		go func() {
			_, errCall := lab.call(t.Context(), "obsolete", "HTTP")
			done <- errCall
		}()
		<-seen
		updated, ok := lab.manager.GetByID("device-transport-0.json")
		if !ok {
			close(gate)
			t.Fatal("credential is missing")
		}
		updated.Disabled = true
		_, errUpdate := lab.manager.Update(coreauth.WithSkipPersist(t.Context()), updated)
		lab.mu.Lock()
		lab.helloGate = nil
		lab.mu.Unlock()
		close(gate)
		if errUpdate != nil {
			t.Fatal(errUpdate)
		}
		if errCall := <-done; errCall == nil {
			t.Fatal("disabled credential survived the handshake boundary")
		}
		lab.requireSends(1)
		updated.Disabled = false
		if _, errEnable := lab.manager.Update(coreauth.WithSkipPersist(t.Context()), updated); errEnable != nil {
			t.Fatal(errEnable)
		}
		lab.requireComplete(lab.call(t.Context(), "enabled", "HTTP"))
		lab.requireSends(2)
		lab.checkReceived()
	})

	t.Run("http1_result_status_change_during_handshake", func(t *testing.T) {
		for _, recovering := range []bool{false, true} {
			t.Run(fmt.Sprintf("recovering=%t", recovering), func(t *testing.T) {
				lab := newCodexDeviceTransportLab(t, certificate, false, true, 1)
				lab.requireComplete(lab.call(t.Context(), "warm", "HTTP"))
				markResult := func(success bool) {
					auth, _ := lab.manager.GetByID("device-transport-0.json")
					result := coreauth.Result{
						AuthID: auth.ID, Provider: "codex", Model: "other-model", Success: success,
						CredentialVersion: auth.CredentialVersion, RegistrationEpoch: auth.RegistrationEpoch,
					}
					if !success {
						result.Error = &coreauth.Error{HTTPStatus: http.StatusServiceUnavailable, Message: "synthetic other-model refusal"}
					}
					lab.manager.MarkResult(t.Context(), result)
				}
				if recovering {
					markResult(false)
				}
				before, _ := lab.manager.GetByID("device-transport-0.json")
				gate, seen := make(chan struct{}), make(chan struct{})
				lab.mu.Lock()
				lab.helloGate, lab.helloSeen = gate, seen
				lab.mu.Unlock()
				type result struct {
					out []byte
					err error
				}
				done := make(chan result, 1)
				go func() {
					out, errCall := lab.call(t.Context(), "status-change", "HTTP")
					done <- result{out, errCall}
				}()
				select {
				case <-seen:
				case callResult := <-done:
					close(gate)
					t.Fatalf("request returned before TLS handshake: err=%v output=%s", callResult.err, callResult.out)
				}
				markResult(recovering)
				after, _ := lab.manager.GetByID("device-transport-0.json")
				lab.mu.Lock()
				lab.helloGate = nil
				lab.mu.Unlock()
				close(gate)
				callResult := <-done
				wantBefore, wantAfter := coreauth.StatusActive, coreauth.StatusError
				if recovering {
					wantBefore, wantAfter = wantAfter, wantBefore
				}
				if before.Status != wantBefore || after.Status != wantAfter {
					t.Fatalf("ordinary result status transition = %s -> %s, want %s -> %s", before.Status, after.Status, wantBefore, wantAfter)
				}
				if before.RegistrationEpoch != after.RegistrationEpoch || before.CredentialVersion != after.CredentialVersion || before.Disabled != after.Disabled || !reflect.DeepEqual(before.Metadata, after.Metadata) || !reflect.DeepEqual(before.Attributes, after.Attributes) {
					t.Fatal("result accounting changed authorization facts")
				}
				lab.requireComplete(callResult.out, callResult.err)
				lab.requireSends(2)
				lab.checkReceived()
			})
		}
	})

	t.Run("concurrent_cancel_isolation", func(t *testing.T) {
		lab := newCodexDeviceTransportLab(t, certificate, true, true, 1)
		lab.hold["cancel"], lab.hold["valid"] = make(chan struct{}), make(chan struct{})
		lab.seen["cancel"], lab.seen["valid"] = make(chan struct{}), make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		type result struct {
			out []byte
			err error
		}
		cancelled, valid := make(chan result, 1), make(chan result, 1)
		go func() {
			out, errCall := lab.call(ctx, "cancel", "SSE")
			cancelled <- result{out, errCall}
		}()
		<-lab.seen["cancel"]
		go func() {
			out, errCall := lab.call(t.Context(), "valid", "SSE")
			valid <- result{out, errCall}
		}()
		<-lab.seen["valid"]
		if lab.accepted.Load() != 1 {
			t.Fatal("concurrent streams did not share the HTTP/2 connection")
		}
		cancel()
		cancelledResult := <-cancelled
		close(lab.hold["valid"])
		if codexDeviceTransportComplete(cancelledResult.out) || ctx.Err() == nil {
			t.Fatal("cancelled request completed as successful business")
		}
		validResult := <-valid
		lab.requireComplete(validResult.out, validResult.err)
		lab.requireSends(2)
		lab.requireComplete(lab.call(t.Context(), "after", "HTTP"))
		lab.requireSends(3)
		if lab.accepted.Load() != 2 {
			t.Fatal("cancelled connection remained available for reuse")
		}
		lab.checkReceived()
	})
}

func codexDeviceTransportCertificate(t *testing.T) string {
	t.Helper()
	key, errKey := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if errKey != nil {
		t.Fatal(errKey)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "device-transport-loopback"}, DNSNames: []string{"chatgpt.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	certificate, errCertificate := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if errCertificate != nil {
		t.Fatal(errCertificate)
	}
	keyDER, errMarshal := x509.MarshalECPrivateKey(key)
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	root := t.TempDir()
	for name, block := range map[string]*pem.Block{
		"cert.pem": {Type: "CERTIFICATE", Bytes: certificate},
		"key.pem":  {Type: "EC PRIVATE KEY", Bytes: keyDER},
	} {
		if errWrite := os.WriteFile(filepath.Join(root, name), pem.EncodeToMemory(block), 0600); errWrite != nil {
			t.Fatal(errWrite)
		}
	}
	return root
}

type codexDeviceTransportConnKey struct{}

type codexDeviceTransportReceived struct {
	body     []byte
	headers  http.Header
	protocol string
}

type codexDeviceTransportLab struct {
	t                *testing.T
	server, proxy    *httptest.Server
	manager          *coreauth.Manager
	cfg              *config.Config
	h2               bool
	publisher        uint64
	connectAttempts  atomic.Int64
	failFirstConnect atomic.Bool
	accepted, sends  atomic.Int64
	mu               sync.Mutex
	received         []codexDeviceTransportReceived
	hellos           [][]string
	helloGate        chan struct{}
	helloSeen        chan struct{}
	hold, seen       map[string]chan struct{}
	tunnels          sync.WaitGroup
}

func newCodexDeviceTransportLab(t *testing.T, certificate tls.Certificate, h2, pooled bool, credentials int) *codexDeviceTransportLab {
	t.Helper()
	lab := &codexDeviceTransportLab{
		t: t, h2: h2, manager: coreauth.NewManager(nil, nil, nil), cfg: codexPreparationConfig(config.CodexConvergenceDevice),
		hold: make(map[string]chan struct{}), seen: make(map[string]chan struct{}),
	}
	lab.cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"transport_removed"}}}
	if pooled {
		lab.publisher = helps.RegisterProxyPoolPublisher()
		helps.AdvanceProxyPoolGeneration(lab.publisher, lab.cfg)
	}
	lab.server = httptest.NewUnstartedServer(http.HandlerFunc(lab.serve))
	lab.server.EnableHTTP2 = h2
	lab.server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, GetConfigForClient: func(info *tls.ClientHelloInfo) (*tls.Config, error) {
		lab.mu.Lock()
		lab.hellos = append(lab.hellos, slices.Clone(info.SupportedProtos))
		gate, seen := lab.helloGate, lab.helloSeen
		lab.helloSeen = nil
		lab.mu.Unlock()
		if seen != nil {
			close(seen)
		}
		if gate != nil {
			<-gate
		}
		return nil, nil
	}}
	lab.server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, codexDeviceTransportConnKey{}, conn)
	}
	lab.server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			lab.accepted.Add(1)
		}
	}
	lab.server.StartTLS()
	lab.proxy = httptest.NewServer(http.HandlerFunc(lab.connect))
	t.Cleanup(func() {
		helps.RetireProxyPoolPublisher(lab.publisher)
		lab.server.CloseClientConnections()
		lab.proxy.Close()
		lab.tunnels.Wait()
		lab.server.Close()
	})
	lab.manager.SetConfig(lab.cfg)
	lab.manager.SetRetryConfig(1, 0, 0)
	lab.manager.RegisterExecutor(NewCodexExecutor(lab.cfg))
	for index := range credentials {
		auth := codexPreparationAuth()
		auth.ID = fmt.Sprintf("device-transport-%d.json", index)
		auth.ProxyURL = lab.proxy.URL
		codexIdentityIsolationRegister(t, lab.manager, auth, "gpt-5.4")
	}
	return lab
}

func (lab *codexDeviceTransportLab) connect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect || r.Host != "chatgpt.com:443" {
		http.Error(w, "synthetic target only", http.StatusForbidden)
		return
	}
	if lab.connectAttempts.Add(1) == 1 && lab.failFirstConnect.Load() {
		conn, _, errHijack := w.(http.Hijacker).Hijack()
		if errHijack != nil {
			lab.t.Error(errHijack)
			return
		}
		_ = conn.Close()
		return
	}
	upstream, errDial := (&net.Dialer{}).DialContext(r.Context(), "tcp", lab.server.Listener.Addr().String())
	if errDial != nil {
		lab.t.Error(errDial)
		return
	}
	client, rw, errHijack := w.(http.Hijacker).Hijack()
	if errHijack != nil {
		_ = upstream.Close()
		lab.t.Error(errHijack)
		return
	}
	lab.tunnels.Add(1)
	defer lab.tunnels.Done()
	defer func() {
		_ = client.Close()
		_ = upstream.Close()
	}()
	if _, errWrite := rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); errWrite != nil {
		lab.t.Error(errWrite)
		return
	}
	if errFlush := rw.Flush(); errFlush != nil {
		lab.t.Error(errFlush)
		return
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(upstream, rw)
		_ = upstream.Close()
		close(done)
	}()
	_, _ = io.Copy(client, upstream)
	_ = client.Close()
	<-done
}

func (lab *codexDeviceTransportLab) serve(w http.ResponseWriter, r *http.Request) {
	body, errRead := codexDeviceTransportDecode(r)
	if errRead != nil {
		lab.t.Error(errRead)
		http.Error(w, "request decode failed", http.StatusBadRequest)
		return
	}
	// Count only requests whose complete business payload reached the receiver.
	sequence := lab.sends.Add(1)
	label := ojson.GetBytesNoCopy(body, "transport_case").String()
	lab.mu.Lock()
	lab.received = append(lab.received, codexDeviceTransportReceived{body, r.Header.Clone(), r.Proto})
	hold, seen := lab.hold[label], lab.seen[label]
	lab.mu.Unlock()
	if seen != nil {
		close(seen)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	conn := r.Context().Value(codexDeviceTransportConnKey{}).(net.Conn)
	switch label {
	case "invalid-gzip":
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = io.WriteString(w, "not a gzip stream")
		return
	case "status-503-once":
		if sequence == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"synthetic explicit refusal"}}`)
			return
		}
	case "close-before-headers":
		_ = conn.Close()
		return
	case "close-before-events":
		w.(http.Flusher).Flush()
		_ = conn.Close()
		return
	case "empty-response":
		return
	}
	if strings.HasPrefix(label, "h2-") && sequence == 1 {
		// Every fault uses the first request on a fresh HTTP/2 connection.
		framer := http2.NewFramer(conn, nil)
		var errFrame error
		switch label {
		case "h2-refused-once":
			errFrame = framer.WriteRSTStream(1, http2.ErrCodeRefusedStream)
		case "h2-unprocessed-goaway-once":
			errFrame = framer.WriteGoAway(0, http2.ErrCodeNo, nil)
		case "h2-processed-goaway":
			errFrame = framer.WriteGoAway(1, http2.ErrCodeNo, nil)
		case "h2-cancel":
			errFrame = framer.WriteRSTStream(1, http2.ErrCodeCancel)
		}
		if errFrame != nil {
			lab.t.Error(errFrame)
		}
		if label == "h2-processed-goaway" {
			_ = conn.Close()
		} else {
			<-r.Context().Done()
		}
		return
	}
	if hold != nil || label == "disconnect" {
		_, _ = io.WriteString(w, "data: "+codexCreatedEvent+"\n\ndata: "+strings.ReplaceAll(codexOutputDeltaEvent, `"hi"`, `"hello"`)+"\n\n")
		w.(http.Flusher).Flush()
		if label == "disconnect" {
			_ = conn.Close()
			return
		}
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	if strings.HasSuffix(r.URL.Path, "/compact") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"compact-ok","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
		return
	}
	for _, event := range []string{codexCreatedEvent, codexInProgressEvent, codexOutputAddedEvent, strings.ReplaceAll(codexOutputDeltaEvent, `"hi"`, `"hello"`), codexCompletedEventBody} {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
	}
}

func codexDeviceTransportDecode(r *http.Request) ([]byte, error) {
	switch r.Header.Get("Content-Encoding") {
	case "zstd":
		reader, errReader := zstd.NewReader(r.Body)
		if errReader != nil {
			return nil, errReader
		}
		defer reader.Close()
		return io.ReadAll(reader)
	case "gzip":
		reader, errReader := gzip.NewReader(r.Body)
		if errReader != nil {
			return nil, errReader
		}
		defer func() {
			if errClose := reader.Close(); errClose != nil {
				log.Error(errClose)
			}
		}()
		return io.ReadAll(reader)
	default:
		return io.ReadAll(r.Body)
	}
}

func (lab *codexDeviceTransportLab) call(ctx context.Context, label, lane string) ([]byte, error) {
	req, opts := codexPreparationFixture("Small")
	doc := ojson.NewDoc(req.Payload)
	turn := ojson.NewDocString(doc.Get("client_metadata.x-codex-turn-metadata").String())
	_ = turn.Set("installation_id", "client-installation")
	_ = turn.Set("thread_id", "thread-turn")
	_ = turn.Set("window_id", "window-turn:0003")
	_ = doc.Set("client_metadata.x-codex-turn-metadata", turn.String())
	_ = doc.Delete("prompt_cache_key")
	_ = doc.Set("transport_case", label)
	_ = doc.Set("transport_removed", true)
	req.Payload = doc.Bytes()
	opts.OriginalRequest = req.Payload
	opts.Headers.Set("X-Codex-Installation-Id", "client-installation")
	opts.Headers.Set("X-Codex-Turn-Metadata", turn.String())
	original := bytes.Clone(req.Payload)
	defer func() {
		if !bytes.Equal(original, req.Payload) {
			lab.t.Error("transport request mutated caller-owned input")
		}
	}()
	if lane != "SSE" {
		if lane == "Compact" {
			opts.Alt = "responses/compact"
		}
		response, errExecute := lab.manager.Execute(ctx, []string{"codex"}, req, opts)
		return response.Payload, errExecute
	}
	response, errStream := lab.manager.ExecuteStream(ctx, []string{"codex"}, req, opts)
	if errStream != nil {
		return nil, errStream
	}
	var output []byte
	var failure error
	for chunk := range response.Chunks {
		output = append(output, chunk.Payload...)
		if chunk.Err != nil {
			failure = chunk.Err
		}
	}
	return output, failure
}

func codexDeviceTransportComplete(output []byte) bool {
	return bytes.Contains(output, []byte("hello")) && bytes.Contains(output, []byte(`"total_tokens":2`))
}

func (lab *codexDeviceTransportLab) requireComplete(output []byte, err error) {
	lab.t.Helper()
	if err != nil || !codexDeviceTransportComplete(output) {
		lab.t.Fatalf("business completion failed: err=%v output=%s", err, output)
	}
}

func (lab *codexDeviceTransportLab) requireSends(want int64) {
	lab.t.Helper()
	if got := lab.sends.Load(); got != want {
		lab.t.Fatalf("received business requests = %d, want %d", got, want)
	}
}

func (lab *codexDeviceTransportLab) checkReceived() {
	lab.t.Helper()
	lab.mu.Lock()
	defer lab.mu.Unlock()
	for _, received := range lab.received {
		body := ojson.Parse(string(received.body))
		if body.Get("audit.#").Int() != 1 || body.Get("instructions").String() != "operator-final" || body.Get("transport_removed").Exists() {
			lab.t.Errorf("final payload rules changed: %s", received.body)
		}
		if got := received.headers.Get("Session_id"); got != codexIdentityDeviceMappedUUID {
			lab.t.Errorf("session identity = %q, want %q", got, codexIdentityDeviceMappedUUID)
		}
		if got := received.headers.Get("X-Codex-Installation-Id"); got != codexIdentityDeviceInstallation {
			lab.t.Errorf("installation identity = %q, want %q", got, codexIdentityDeviceInstallation)
		}
		turn := ojson.Parse(body.Get("client_metadata.x-codex-turn-metadata").String())
		if turn.Get("turn_id").String() != "turn-A" || turn.Get("turn_started_at_unix_ms").Int() != 1796160000123 || turn.Get("extension").Raw != "9007199254740993" {
			lab.t.Errorf("turn metadata changed: %s", turn.Raw)
		}
		wantProtocol := "HTTP/1.1"
		if lab.h2 {
			wantProtocol = "HTTP/2.0"
		}
		if received.protocol != wantProtocol {
			lab.t.Errorf("received protocol = %q, want %q", received.protocol, wantProtocol)
		}
	}
	if len(lab.hellos) == 0 {
		lab.t.Error("no real TLS handshake was observed")
	}
	for _, offered := range lab.hellos {
		if !slices.Contains(offered, "h2") || !slices.Contains(offered, "http/1.1") {
			lab.t.Errorf("Chrome ALPN offer changed: %v", offered)
		}
	}
}
