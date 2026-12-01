package executor

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexRefreshSIWCAliasRejectsForeignReceipt(t *testing.T) {
	for _, scenario := range []string{"alias-conflict", "siwc-canonical-priority", "partition-independent", "outer-canonical-priority"} {
		t.Run(scenario, func(t *testing.T) {
			var network atomic.Int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				network.Add(1)
				w.WriteHeader(http.StatusBadGateway)
			}))
			defer proxy.Close()
			dir := t.TempDir()
			path := filepath.Join(dir, "member.json")
			metadata := map[string]any{
				"type": "codex", "access_token": "outer", "expired": "2099-01-01T00:00:00Z", "use_siwc": true,
				"siwc": map[string]any{"access": deviceRound3Token(ojson.NewDocString(`{"iss":"issuer","sub":"member-B"}`)), "refresh_token": "grant", "client_id": "issued", "expired": "2000-01-01T00:00:00Z"},
			}
			client, grant := "issued", "grant"
			wantConflict := scenario == "alias-conflict"
			tokenA := deviceRound3Token(ojson.NewDocString(`{"iss":"issuer","sub":"member-A"}`))
			tokenB := deviceRound3Token(ojson.NewDocString(`{"iss":"issuer","sub":"member-B"}`))
			siwc := metadata["siwc"].(map[string]any)
			if scenario == "siwc-canonical-priority" {
				siwc["access_token"] = tokenB
				siwc["access"] = tokenA
			}
			if scenario == "partition-independent" {
				metadata["access_token"] = tokenA
			}
			if scenario == "outer-canonical-priority" {
				metadata["access_token"] = tokenB
				metadata["access"] = tokenA
				metadata["expired"] = "2000-01-01T00:00:00Z"
				metadata["refresh_token"] = "outer-grant"
				siwc["expired"] = "2099-01-01T00:00:00Z"
				siwc["access"] = tokenA
				client, grant = codexauth.ClientID, "outer-grant"
			}
			originalOuter := metadata["access_token"]
			originalSIWC := siwc["access"]
			doc := ojson.NewDoc(nil)
			for key, value := range metadata {
				if err := doc.Set(key, value); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, doc.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			auth := &cliproxyauth.Auth{ID: "member.json", FileName: "member.json", Provider: "codex", Status: cliproxyauth.StatusActive, ProxyURL: proxy.URL, Metadata: metadata, Attributes: map[string]string{cliproxyauth.AttributePath: path, cliproxyauth.AttributeSource: path, cliproxyauth.AttributeSourceBackend: cliproxyauth.AuthSourceFile}}
			auth.BindCodexFileSource(path, doc.Bytes())
			manager := cliproxyauth.NewManager(nil, nil, nil)
			auth, err := manager.Register(t.Context(), auth)
			if err != nil {
				t.Fatal(err)
			}
			if !auth.IsActiveCodexFileCredential() {
				t.Fatal("fixture is not an active file OAuth credential")
			}
			journal := &codexauth.FileRefreshJournal{Dir: t.TempDir()}
			key := fmt.Sprintf("%x", sha256.Sum256([]byte(client+"\x00"+grant)))
			if claimed, err := journal.RefreshClaim(t.Context(), key); err != nil || !claimed {
				t.Fatalf("claim=%t err=%v", claimed, err)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256([]byte(`["string:member-B"]`)))
			if wantConflict {
				digest = strings.Repeat("a", 64)
			}
			receipt := fmt.Sprintf(`{"request_identity":{"subject":%q},"value":{"access_token":"foreign","refresh_token":"next","client_id":"issued","expired":"2099-01-01T00:00:00Z"}}`, digest)
			if err := journal.RefreshComplete(t.Context(), key, []byte(receipt)); err != nil {
				t.Fatal(err)
			}
			refreshed, err := NewCodexExecutor(&config.Config{AuthDir: dir}).Refresh(codexauth.WithRefreshJournal(t.Context(), journal), auth)
			if wantConflict {
				if !codexauth.IsRefreshOutcomeUnknown(err) || !strings.Contains(err.Error(), "receipt-identity-mismatch") {
					t.Fatalf("foreign SIWC receipt accepted: %v", err)
				}
			} else {
				if err != nil {
					t.Fatalf("valid selected partition rejected: %v", err)
				}
				nextSIWC := refreshed.Metadata["siwc"].(map[string]any)
				if scenario == "outer-canonical-priority" {
					if refreshed.Metadata["access_token"] != "foreign" || codexauth.SIWCAccessToken(nextSIWC) != originalSIWC {
						t.Fatal("outer refresh changed wrong partition")
					}
				} else if refreshed.Metadata["access_token"] != originalOuter || codexauth.SIWCAccessToken(nextSIWC) != "foreign" {
					t.Fatal("SIWC refresh changed wrong partition")
				}
			}
			if network.Load() != 0 {
				t.Fatalf("replayed consumed grant: network=%d", network.Load())
			}
			after, readErr := os.ReadFile(path)
			if readErr != nil || wantConflict && string(after) != doc.String() {
				t.Fatalf("foreign receipt altered source: %v", readErr)
			}
		})
	}
}
