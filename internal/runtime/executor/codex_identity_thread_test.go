package executor

import (
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Check both literal references against the thread the receiver actually saw.
func codexIdentityLinked(w, parent codexIdentityWire) bool {
	m := ojson.GetBytes(w.body, "client_metadata")
	turn := ojson.Parse(m.Get("x-codex-turn-metadata").String())
	thread := m.Get("thread_id").String()
	previous := ojson.GetBytes(parent.body, "client_metadata.thread_id").String()
	return thread != "" && previous != "" && thread != previous && turn.Get("thread_id").String() == thread &&
		turn.Get("parent_thread_id").String() == previous && turn.Get("forked_from_thread_id").String() == previous
}

func TestCodexIdentityThreeLevels(t *testing.T) {
	for _, path := range identityPaths {
		for _, field := range []string{"none", "parent_thread_id", "parentThreadId", "parentThreadID", "forked_from_thread_id",
			"metadata.parent_thread_id", "metadata.parentThreadId", "metadata.forked_from_thread_id",
			"extra_body.parent_thread_id", "extra_body.parentThreadId", "extra_body.forked_from_thread_id", "conflict"} {
			t.Run(path+"/"+field, func(t *testing.T) {
				send := identityChain(t, path)
				root := send("root", "", "", "", identityConfig())
				extra, value := field, "root"
				switch field {
				case "none":
					extra = ""
				case "conflict":
					extra, value = "parent_thread_id", "other"
				}
				child := send("child", "root", extra, value, identityConfig())
				grand := send("grand", "child", extra, "child", identityConfig())
				leaf := send("leaf", "grand", "", "", identityConfig())
				if extra != "" && ojson.GetBytes(child.body, extra).String() != value {
					t.Error("extra reference rewritten")
				}
				for i, w := range []codexIdentityWire{child, grand, leaf} {
					if codexIdentityLinked(w, []codexIdentityWire{root, child, grand}[i]) != (field != "conflict") {
						t.Errorf("unexpected link at generation %d", i+2)
					}
					turn := ojson.GetBytes(w.body, "client_metadata.x-codex-turn-metadata").String()
					if ojson.Get(turn, "forked_from_id").String() != "thread-A" || ojson.Get(turn, "turn_started_at_unix_ms").Raw != "9007199254740993" {
						t.Error("opaque ID or timestamp changed")
					}
				}
			})
		}
	}
}

func identityChain(t *testing.T, path string) func(string, string, string, string, *config.Config) codexIdentityWire {
	t.Helper()
	url, wire := codexIdentityServer(t)
	a, req, opts := codexIdentityFixture(url)
	session := uuid.NewString()
	opts.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: t.Name()}
	opts.Headers = make(http.Header)
	ws := strings.HasPrefix(path, "ws")
	if ws {
		opts.Metadata[coreexecutor.ExecutionSessionMetadataKey] = session
		t.Cleanup(func() { NewCodexWebsocketsExecutor(identityConfig()).CloseExecutionSession(session) })
	}
	return func(thread, parent, extra, value string, cfg *config.Config) codexIdentityWire {
		t.Helper()
		if !ws {
			header := parent
			if header == "" {
				header = thread
			}
			opts.Headers.Set("Session-Id", session)
			opts.Headers.Set("Thread-Id", header)
		}
		req.Payload = codexThreadFixture(t, session, thread, parent, parent)
		if extra != "" {
			doc := ojson.NewDoc(req.Payload)
			if err := doc.Set(extra, value); err != nil {
				t.Fatal(err)
			}
			req.Payload = doc.Bytes()
		}
		sendIdentityRequest(t, path, cfg, a, req, opts)
		return <-wire
	}
}

func TestCodexIdentityThreadFinalEvidence(t *testing.T) {
	const field = "metadata.parent_thread_id"
	for _, path := range identityPaths {
		for _, op := range []string{"add-raw", "add-mapped", "remove", "move", "replace-mapped", "replace-other", "type", "blank", "trim", "keep", "unrelated"} {
			t.Run(path+"/"+op, func(t *testing.T) {
				send := identityChain(t, path)
				root := send("root", "", "", "", identityConfig())
				mapped := ojson.GetBytes(root.body, "client_metadata.thread_id").String()
				extra := field
				cfg := identityConfig()
				models := []config.PayloadModelRule{{Name: "*"}}
				params := map[string]any{"audit.-1": "once"}
				switch op {
				case "add-raw":
					extra = ""
					params[field] = "root"
				case "add-mapped":
					extra = ""
					params[field] = mapped
				case "remove", "move":
					cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{field}}}
					if op == "move" {
						params["extra_body.parent_thread_id"] = "root"
					}
				case "blank":
					params[field] = " "
				case "trim":
					params[field] = " root "
				case "replace-mapped":
					params[field] = mapped
				case "replace-other":
					params[field] = "other"
				case "type":
					params[field] = 123
				case "keep":
					params[field] = "root"
				case "unrelated":
					params["metadata.note"] = "keep"
				}
				cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: params}}
				child := send("child", "root", extra, "root", cfg)
				grand := send("grand", "child", "", "", identityConfig())
				if !codexIdentityLinked(child, root) || ojson.GetBytes(child.body, "audit").Raw != `["once"]` {
					t.Fatal("client request was not projected and finalized once")
				}
				got := ojson.GetBytes(child.body, field)
				if op == "remove" && got.Exists() || op == "type" && got.Type != ojson.Number || strings.HasSuffix(op, "mapped") && got.String() != mapped ||
					op == "move" && (got.Exists() || ojson.GetBytes(child.body, "extra_body.parent_thread_id").String() != "root") {
					t.Fatal("operator rule lost")
				}
				if codexIdentityLinked(grand, child) != (op == "keep" || op == "unrelated") {
					t.Error("unexpected observation after final rules")
				}
			})
		}
	}
}
