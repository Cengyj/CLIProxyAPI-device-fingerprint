package helps

import (
	"context"
	"net/http"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// CodexHTTPHeaderFinalizer also runs on the uncompressed retry. The request
// context carries the original association chosen before payload overrides.
func CodexHTTPHeaderFinalizer(auth *cliproxyauth.Auth, source http.Header, model string, endpoint CodexEndpoint, doc *ojson.Doc) func(*http.Request) error {
	return func(r *http.Request) error {
		return FinalizeCodexFingerprintHeaders(r.Context(), r.Header, auth, source, model, endpoint, doc)
	}
}

func FinalizeCodexFingerprintHeaders(ctx context.Context, headers http.Header, auth *cliproxyauth.Auth, clientHeaders http.Header, model string, endpoint CodexEndpoint, doc *ojson.Doc) error {
	s := fingerprintView(ctx)
	if s == nil {
		return nil
	}
	return finalizeCodexFingerprintHeaders(ctx, s, headers, auth, clientHeaders, registry.ModelOverrideHeaders(model), endpoint, doc)
}

// FinalizeCodexWebsocketHeaders uses the model settings already applied before
// metadata validation. Do not repeat the implicit session fallback here.
func FinalizeCodexWebsocketHeaders(ctx context.Context, headers http.Header, auth *cliproxyauth.Auth, clientHeaders http.Header, overrides map[string]string, useSIWC bool, doc *ojson.Doc) error {
	s := fingerprintView(ctx)
	if s == nil {
		return nil
	}
	return finalizeCodexFingerprintHeaders(ctx, s, headers, auth, clientHeaders, overrides, CodexWebsocketDestination(useSIWC), doc)
}

func finalizeCodexFingerprintHeaders(ctx context.Context, s *CodexFingerprintSnapshot, headers http.Header, auth *cliproxyauth.Auth, clientHeaders http.Header, overrides map[string]string, endpoint CodexEndpoint, doc *ojson.Doc) error {
	if err := ApplyCodexFingerprintHeaders(ctx, headers); err != nil {
		return err
	}
	if endpoint == CodexResponses {
		ProjectCodexFingerprintHTTPHeaders(ctx, headers)
	}
	if s.isolated() && endpoint != CodexRestricted {
		if endpoint == CodexCompact {
			projectCompactHeaders(ctx, s, headers, clientHeaders)
		}
		applyCodexBetaFeatures(headers, clientHeaders, endpoint, doc)
	}
	GuardCodexFingerprintTurnState(ctx, auth, headers)
	if auth != nil {
		request := (&http.Request{Header: headers}).WithContext(ctx)
		util.ApplyCustomHeadersFromAttrs(request, auth.Attributes, clientHeaders)
	}
	for key, value := range overrides {
		setFingerprintHeader(headers, key, value)
	}
	return nil
}

// NewCodexHTTPClient keeps the endpoint's transport and observes response
// headers only when the selected credential has an active turn state scope.
func NewCodexHTTPClient(ctx context.Context, cfg *config.Config, auth *cliproxyauth.Auth, legacyUTLS bool) (*http.Client, error) {
	var client *http.Client
	if legacyUTLS {
		client = NewUtlsHTTPClient(ctx, cfg, auth, 0)
	} else {
		client = NewProxyAwareHTTPClient(ctx, cfg, auth, 0)
	}
	if scope, ok := codexFingerprintTurnStateScope(ctx, auth); ok {
		next := client.Transport
		if next == nil {
			next = http.DefaultTransport
		}
		client.Transport = &codexTurnStateTransport{next: next, scope: scope}
	}
	return client, nil
}

// CodexTurnMetadataDefault keeps the original envelope available when
// EnsureHeader sees only the first, blank occurrence.
func CodexTurnMetadataDefault(ctx context.Context, headers http.Header) string {
	if fingerprintView(ctx).isolated() {
		return firstNonemptyFingerprintHeader(headers, "X-Codex-Turn-Metadata")
	}
	return ""
}
