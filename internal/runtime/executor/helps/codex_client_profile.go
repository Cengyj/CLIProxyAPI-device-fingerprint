package helps

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

const codexConvergenceUserAgent = "codex_cli_rs/0.149.1 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9"

type codexClientProfileKey struct{}

// Product and source snapshots are immutable for one business preparation. A
// missing final session is generated once on demand, including across encoding
// retries. An existing session does not consume randomness.
type codexClientProfile struct {
	defaults config.CodexHeaderDefaults
	reason   string
	source   CodexClientVersionSnapshot
	random   io.Reader
	once     sync.Once
	session  string
	err      error
}

// WithCodexClientProfile captures the static fallback profile without learning
// from caller headers. Only enabled, ordinary OAuth model paths call it.
func WithCodexClientProfile(ctx context.Context, defaults config.CodexHeaderDefaults, source CodexClientVersionSnapshot) (context.Context, error) {
	return withCodexClientProfileRandom(ctx, defaults, source, rand.Reader)
}

func withCodexClientProfileRandom(ctx context.Context, defaults config.CodexHeaderDefaults, source CodexClientVersionSnapshot, random io.Reader) (context.Context, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	resolved, reason := resolveCodexStaticClientProfile(defaults)
	return context.WithValue(ctx, codexClientProfileKey{}, &codexClientProfile{defaults: resolved, reason: reason, source: source, random: random}), nil
}

func (p *codexClientProfile) fallbackSession() (string, error) {
	p.once.Do(func() {
		if p.random == nil {
			p.err = fmt.Errorf("prepare codex client profile session: random source is nil")
			return
		}
		id, errRandom := uuid.NewRandomFromReader(p.random)
		if errRandom != nil {
			p.err = fmt.Errorf("prepare codex client profile session: %w", errRandom)
			return
		}
		p.session = id.String()
	})
	return p.session, p.err
}

// CodexConvergenceCarrier uses the same discovery snapshot as the request's
// version requirement. A false result leaves the original off path unchanged.
func CodexConvergenceCarrier(ctx context.Context, override string) (string, bool) {
	profile := codexClientProfileFromContext(ctx)
	if profile == nil {
		return "", false
	}
	return profile.source.Carrier(override), true
}

// ApplyCodexClientProfileHeaders is the final product-header layer, after auth
// and model overrides. Payload fields are never read or written here. Static
// header defaults represent the selected profile; inbound products are not
// learned. Identity/cache adapters run before this call.
func ApplyCodexClientProfileHeaders(ctx context.Context, headers http.Header, model string, websocket bool) error {
	profile := codexClientProfileFromContext(ctx)
	if profile == nil || headers == nil {
		return nil
	}
	fallbackSession := ""
	if codexIdentityHeaderValue(headers, "Session_id") == "" {
		var errSession error
		fallbackSession, errSession = profile.fallbackSession()
		if errSession != nil {
			return errSession
		}
	}
	for key := range headers {
		switch strings.ToLower(key) {
		case "version", "user-agent", "openai-beta", "x-codex-beta-features", "originator":
			delete(headers, key)
		}
	}
	setCodexProductHeaders(headers, profile.defaults)
	if fallbackSession != "" {
		codexIdentitySetHeader(headers, "Session_id", fallbackSession)
	}
	if websocket {
		headers.Set("OpenAI-Beta", "responses_websockets=2026-02-06")
		model = ""
	}
	required := profile.source.Required(model)
	result := ApplyCodexClientVersionHeaders(headers, required, false)
	// Validate the completed, upgraded bundle before the transport omits its UA.
	// Never repair one product field by mixing it with another product's defaults.
	if headers.Get("User-Agent") == "" || headers.Get("Originator") == "" || !codexStaticProductPairValid(headers.Get("User-Agent"), headers.Get("Originator")) {
		setCodexProductHeaders(headers, defaultCodexStaticClientProfile())
		result = ApplyCodexClientVersionHeaders(headers, required, false)
		result.Reason = "invalid_product_fallback"
	}
	if websocket {
		headers.Del("User-Agent")
	}
	LogWithRequestID(ctx).WithFields(map[string]any{
		"client_profile": "static", "client_profile_reason": profile.reason, "client_version_reason": result.Reason,
		"client_version_source_revision": profile.source.Diagnostics().Generation,
		"client_version_model":           model, "client_profile_websocket": websocket,
	}).Debug("codex convergence client product headers prepared")
	return nil
}

func setCodexProductHeaders(headers http.Header, profile config.CodexHeaderDefaults) {
	headers.Set("User-Agent", profile.UserAgent)
	headers.Set("Originator", profile.Originator)
	headers.Del("Version")
	if profile.Version != "" {
		headers.Set("Version", profile.Version)
	}
	headers.Del("X-Codex-Beta-Features")
	if profile.BetaFeatures != "" {
		headers.Set("X-Codex-Beta-Features", profile.BetaFeatures)
	}
}

func codexClientProfileFromContext(ctx context.Context) *codexClientProfile {
	if ctx == nil {
		return nil
	}
	profile, _ := ctx.Value(codexClientProfileKey{}).(*codexClientProfile)
	return profile
}
