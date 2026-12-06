package helps

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexReferenceDeviceRejectsDuplicateCacheIdentity(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	auth := &coreauth.Auth{ID: "fixture", Provider: "codex", Metadata: map[string]any{"account_id": "account", "chatgpt_user_id": "user"}}
	for name, raw := range map[string]string{
		"literal": `{"prompt_cache_key":"first","prompt_cache_key":"second"}`,
		"escaped": `{"prompt_cache_key":"first","prompt_cache_\u006bey":"second"}`,
	} {
		t.Run(name, func(t *testing.T) {
			doc := ojson.NewDocString(raw)
			_, err := PrepareCodexIdentity(context.Background(), cfg, auth, false, http.Header{}, []byte(raw), doc)
			if err == nil || !strings.Contains(err.Error(), "duplicate") {
				t.Errorf("ambiguous cache identity was accepted: %v", err)
			}
			snapshot, errClean := PrepareCodexIdentity(context.Background(), cfg, auth, false, http.Header{}, []byte(`{}`), ojson.NewDocString(`{}`))
			if errClean != nil {
				t.Fatal(errClean)
			}
			if errFinal := CheckCodexIdentityFinal(snapshot, []byte(raw)); errFinal == nil {
				t.Error("final configured duplicate cache identity was accepted")
			}
		})
	}
}
