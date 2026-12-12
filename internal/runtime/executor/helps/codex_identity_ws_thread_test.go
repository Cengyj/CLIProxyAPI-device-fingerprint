package helps

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type identitySocketTest struct {
	auth    *coreauth.Auth
	opts    coreexecutor.Options
	bound   CodexHandshake
	session string
}

func newIdentitySocketTest(t *testing.T) identitySocketTest {
	return identitySocketTest{auth: identityTestAuth(), session: "session", opts: coreexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAIResponse,
		Metadata:     map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name(), coreexecutor.CallerScopeMetadataKey: "caller"},
		Headers:      http.Header{"Thread-Id": {"R"}},
	}}
}

func (fixture identitySocketTest) prepare(t *testing.T, id, parent string) (*CodexIdentitySnapshot, CodexThreadObservation, http.Header) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence = config.CodexIdentityConvergenceConfig{Mode: "device", InstallationID: "fixed"}
	turn := ojson.NewDocString(`{"turn_id":"keep"}`)
	doc := ojson.NewDocString(`{"model":"synthetic","input":"text"}`)
	for k, v := range map[string]string{"session_id": fixture.session, "thread_id": id} {
		_ = turn.Set(k, v)
		_ = doc.Set("client_metadata."+k, v)
	}
	if parent != "" {
		_ = turn.Set("parent_thread_id", parent)
		_ = turn.Set("forked_from_thread_id", parent)
	}
	_ = doc.Set("client_metadata.x-codex-turn-metadata", turn.String())
	req := coreexecutor.Request{Model: "synthetic", Payload: doc.Bytes()}
	ctx, err := WithCodexIdentity(t.Context(), cfg, fixture.auth, false, &req, &fixture.opts, true, func() CodexHandshake { return fixture.bound })
	if err != nil {
		t.Fatal(err)
	}
	s := CodexIdentity(ctx)
	h := s.CacheHeaders()
	s.ApplyHeaders(h, fixture.opts.Headers)
	final := ojson.NewDoc(req.Payload)
	if err := s.ProjectBody(final); err != nil {
		t.Fatal(err)
	}
	checked, err := s.CheckFrame(final.Bytes(), false)
	if err != nil {
		t.Fatal(err)
	}
	return s, checked.Observation(h), h
}

func TestCodexIdentityHTTPObservationRebuild(t *testing.T) {
	f := newIdentitySocketTest(t)
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	req := coreexecutor.Request{Payload: []byte(`{"client_metadata":{"session_id":"s","thread_id":"R","x-codex-turn-metadata":"{\"session_id\":\"s\",\"thread_id\":\"R\"}"}}`)}
	ctx, err := WithCodexIdentity(t.Context(), cfg, f.auth, false, &req, &f.opts, false)
	if err != nil {
		t.Fatal(err)
	}
	s := CodexIdentity(ctx)
	doc := ojson.NewDoc(req.Payload)
	if err = s.ProjectBody(doc); err != nil {
		t.Fatal(err)
	}
	ctx, err = s.CheckHTTPBody(ctx, doc.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	request := (&http.Request{Header: make(http.Header)}).WithContext(ctx)
	if CodexHTTPThread(request).attempt == nil {
		t.Fatal("expected observation")
	}
	for _, changed := range []string{`{}`, `{"x":1,"x":2}`} {
		next, errCheck := s.CheckHTTPBody(ctx, []byte(changed))
		if (errCheck != nil) != (changed != `{}`) || CodexHTTPThread(request.WithContext(next)).attempt != nil {
			t.Error("reused a previous body's observation")
		}
	}
	request.Header.Set("Thread-Id", "changed")
	if CodexHTTPThread(request).attempt != nil {
		t.Fatal("late header override retained observation")
	}
}

func TestCodexIdentityWSObservationExpiryRetry(t *testing.T) {
	f := newIdentitySocketTest(t)
	root, first, h := f.prepare(t, "R", "")
	f.bound = root.Handshake(h)
	check := func(thread, parent string, want bool) {
		t.Helper()
		s, _, _ := f.prepare(t, thread, parent)
		if s.ThreadBound() != want {
			t.Fatalf("edge %s -> %s: want %t", parent, thread, want)
		}
	}
	check("C", "R", false)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	first.Commit(cancelled, f.bound)
	check("C", "R", false)
	// Only the successful retry has authority to create a root.
	root, retry, h := f.prepare(t, "R", "")
	retry.Commit(t.Context(), f.bound)
	check("C", "R", true)
	child, sent, _ := f.prepare(t, "C", "R")
	check("D", "C", false)
	stale := f.bound
	f.bound = root.Handshake(h)
	sent.Commit(t.Context(), f.bound)
	check("D", "C", false)
	check("C", "R", false)
	f.bound = stale
	child, sent, _ = f.prepare(t, "C", "R")
	sent.Commit(t.Context(), f.bound)
	check("D", "C", true)
	control := CodexIdentity(child.DuplexContext(child.Context(t.Context())))
	if control.ThreadBound() || control.thread != nil {
		t.Fatal("control frame retained parent")
	}
	expire := func(s *CodexIdentitySnapshot) {
		k := f.bound.threadKey(s.thread.marker)
		b := codexThreads.shard(k)
		b.mu.Lock()
		b.expires[k] = time.Unix(1, 0)
		b.mu.Unlock()
	}
	expire(child)
	sent.Commit(t.Context(), f.bound)
	check("D", "C", false)
	child, sent, _ = f.prepare(t, "C", "R")
	sent.Commit(t.Context(), f.bound)
	check("D", "C", true)
	expire(root)
	retry.Commit(t.Context(), f.bound)
	check("D", "C", false)
	check("C", "R", false)
}

func TestCodexIdentityWSConcurrentSiblings(t *testing.T) {
	f := newIdentitySocketTest(t)
	root, first, h := f.prepare(t, "R", "")
	f.bound = root.Handshake(h)
	first.Commit(t.Context(), f.bound)
	start := make(chan struct{})
	var wait sync.WaitGroup
	for i := range 48 {
		wait.Go(func() {
			<-start
			id := fmt.Sprintf("child-%d", i)
			s, obs, _ := f.prepare(t, id, "R")
			if !s.ThreadBound() {
				t.Error("root rejected")
				return
			}
			obs.Commit(t.Context(), f.bound)
			nested, _, _ := f.prepare(t, "leaf", id)
			if !nested.ThreadBound() {
				t.Error("sibling lost its own branch")
			}
		})
	}
	close(start)
	wait.Wait()
	for _, change := range []string{"caller", "account", "credential", "member", "session", "execution", "anonymous", "root", "self", "reconnect", "expired-header", "token"} {
		t.Run(change, func(t *testing.T) {
			next := f
			next.auth = f.auth.Clone()
			next.opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: f.opts.Metadata[coreexecutor.ExecutionSessionMetadataKey], coreexecutor.CallerScopeMetadataKey: "caller"}
			next.opts.Headers = f.opts.Headers.Clone()
			switch change {
			case "caller":
				next.opts.Metadata[coreexecutor.CallerScopeMetadataKey] = "different"
			case "account":
				next.auth.Metadata["account_id"] = "different"
			case "credential":
				next.auth.ID = "another"
			case "member":
				next.auth.Metadata["chatgpt_user_id"] = "another"
			case "execution":
				next.opts.Metadata[coreexecutor.ExecutionSessionMetadataKey] = "another"
			case "anonymous":
				delete(next.opts.Metadata, coreexecutor.CallerScopeMetadataKey)
			case "session":
				next.session = "another"
			case "root":
				next.opts.Headers.Set("Thread-Id", "unknown")
			case "self":
				next.opts.Headers.Set("X-Codex-Turn-Metadata", `{"thread_id":"R","session_id":"session","parent_thread_id":"R"}`)
			case "reconnect":
				next.bound = root.Handshake(h)
			case "expired-header":
				next.opts.Headers.Set("Thread-Id", " ")
			case "token":
				next.auth.Metadata["access_token"] = "rotated"
			}
			s, _, _ := next.prepare(t, "leaf", "child-1")
			if s.ThreadBound() != (change == "token") {
				t.Error("connection proof crossed a boundary or was lost")
			}
		})
	}
}
