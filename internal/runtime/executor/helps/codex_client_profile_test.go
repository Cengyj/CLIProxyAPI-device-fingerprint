package helps

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Expectations follow codex_auth.go and applyCodexIdentityFingerprintHeaders
// in the reference, using its static fallback (no learned profile available).
func TestCodexClientProfileFinalBundle(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		defaults                   config.CodexHeaderDefaults
		ws                         bool
		model, wantVersion, wantUA string
	}{
		{name: "cold_http", wantVersion: "0.159.1", wantUA: "codex_cli_rs/0.159.1 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9"},
		{name: "model_minimum", model: "model-a", wantVersion: "0.201.0", wantUA: "codex_cli_rs/0.201.0 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9"},
		{name: "suffix_not_stripped", model: "model-a(high)", wantVersion: "0.159.1", wantUA: "codex_cli_rs/0.159.1 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9"},
		{name: "ws_no_model_context", ws: true, model: "model-a", wantVersion: "0.159.1"},
		{name: "high_version_low_ua", defaults: config.CodexHeaderDefaults{Version: "0.300.0", UserAgent: "codex_cli_rs/0.100.0"}, wantVersion: "0.300.0", wantUA: "codex_cli_rs/0.100.0"},
		{name: "high_ua_missing_version", defaults: config.CodexHeaderDefaults{UserAgent: "codex_cli_rs/0.300.0"}, wantUA: "codex_cli_rs/0.300.0"},
		{name: "low_version_high_ua", defaults: config.CodexHeaderDefaults{Version: "0.100.0", UserAgent: "codex_cli_rs/0.300.0"}, wantVersion: "0.159.1", wantUA: "codex_cli_rs/0.159.1"},
		{name: "unrecognized_ua", defaults: config.CodexHeaderDefaults{UserAgent: "client/1.0", Originator: "configured", BetaFeatures: "configured-beta"}, wantVersion: "0.159.1", wantUA: "codex_cli_rs/0.159.1 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := CodexClientVersionSnapshot{minimums: map[string]string{"model-a": "0.201.0"}}
			ctx, err := WithCodexClientProfile(t.Context(), tc.defaults, snapshot)
			if err != nil {
				t.Fatal(err)
			}
			h := http.Header{"user-agent": {"auth-agent"}, "Version": {"9.999.0"}, "Originator": {"client"}, "Openai-Beta": {"client-beta"}, "X-Codex-Beta-Features": {"client-feature"}, "session_id": {"cache-domain"}, "X-Unrelated": {"keep"}}
			if errApply := ApplyCodexClientProfileHeaders(ctx, h, tc.model, tc.ws); errApply != nil {
				t.Fatal(errApply)
			}
			if h.Get("Version") != tc.wantVersion || h.Get("User-Agent") != tc.wantUA {
				t.Fatalf("headers=%v want version=%q UA=%q", h, tc.wantVersion, tc.wantUA)
			}
			wantOriginator := "codex_cli_rs"
			if tc.defaults.Originator != "" {
				wantOriginator = tc.defaults.Originator
			}
			wantFeatures := tc.defaults.BetaFeatures
			if tc.name == "unrecognized_ua" {
				wantOriginator = "codex_cli_rs"
				wantFeatures = ""
			}
			if h.Get("Originator") != wantOriginator || h.Get("X-Codex-Beta-Features") != wantFeatures {
				t.Errorf("profile fields mismatch: %v", h)
			}
			wantBeta := ""
			if tc.ws {
				wantBeta = "responses_websockets=2026-02-06"
			}
			if h.Get("OpenAI-Beta") != wantBeta || h.Get("X-Unrelated") != "keep" {
				t.Errorf("bundle overwrite mismatch: %v", h)
			}
			if len(h["session_id"]) != 1 || h["session_id"][0] != "cache-domain" {
				t.Errorf("cache session changed: %v", h)
			}
			count := 0
			for key := range h {
				if strings.EqualFold(key, "session_id") {
					count++
				}
			}
			if count != 1 {
				t.Errorf("duplicate session keys: %v", h)
			}
			before := h.Clone()
			if errApply := ApplyCodexClientProfileHeaders(ctx, h, tc.model, tc.ws); errApply != nil {
				t.Fatal(errApply)
			}
			if !reflect.DeepEqual(before, h) {
				t.Errorf("encoding resend changed profile: before=%v after=%v", before, h)
			}
		})
	}
}

// Full header preparation must preserve static product details when the observed
// release or model floor raises only the version. Literal expected bundles cover
// the low-version path missed by version-only deployment assertions.
func TestCodexClientProfileRaiseKeepsStaticBundle(t *testing.T) {
	for _, tc := range []struct {
		name, ua, version, model, expectedUA, expectedVersion string
		ws                                                    bool
	}{
		{name: "low_release", ua: "codex_cli_rs/0.1.0 (Mac OS 26.3.1; arm64) review", version: "0.1.0", expectedUA: "codex_cli_rs/0.174.0 (Mac OS 26.3.1; arm64) review", expectedVersion: "0.174.0"},
		{name: "low_ua_only", ua: "codex_cli_rs/0.1.0 (Linux; x86_64) custom", expectedUA: "codex_cli_rs/0.174.0 (Linux; x86_64) custom", expectedVersion: "0.174.0"},
		{name: "model_floor", ua: "codex_cli_rs/0.1.0 (Windows NT 10.0) custom", model: "higher", expectedUA: "codex_cli_rs/0.200.0 (Windows NT 10.0) custom", expectedVersion: "0.200.0"},
		{name: "explicit_version_precedes_ua", ua: "codex_cli_rs/0.1.0 (Linux) custom", version: "9.8.7", expectedUA: "codex_cli_rs/0.1.0 (Linux) custom", expectedVersion: "9.8.7"},
		{name: "websocket", ua: "codex_cli_rs/0.1.0 (Mac OS 26.3.1) review", version: "0.1.0", model: "higher", expectedVersion: "0.174.0", ws: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defaults := config.CodexHeaderDefaults{UserAgent: tc.ua, Version: tc.version, Originator: "codex_cli_rs", BetaFeatures: "preserved-beta"}
			snapshot := CodexClientVersionSnapshot{official: "0.174.0", minimums: map[string]string{"higher": "0.200.0"}}
			ctx, err := WithCodexClientProfile(t.Context(), defaults, snapshot)
			if err != nil {
				t.Fatal(err)
			}
			headers := http.Header{"Session_id": {"client-session"}}
			for range 2 {
				if err := ApplyCodexClientProfileHeaders(ctx, headers, tc.model, tc.ws); err != nil {
					t.Fatal(err)
				}
				if headers.Get("User-Agent") != tc.expectedUA || headers.Get("Version") != tc.expectedVersion || headers.Get("Originator") != "codex_cli_rs" || headers.Get("X-Codex-Beta-Features") != "preserved-beta" || headers.Get("Session_id") != "client-session" {
					t.Fatalf("static product or session changed: %v", headers)
				}
			}
		})
	}
}

func TestCodexClientProfileScope(t *testing.T) {
	h := http.Header{"User-Agent": {"original"}, "Version": {"low"}}
	before := h.Clone()
	if errApply := ApplyCodexClientProfileHeaders(context.Background(), h, "", false); errApply != nil {
		t.Fatal(errApply)
	}
	if !reflect.DeepEqual(h, before) {
		t.Fatal("off changed headers")
	}
	if _, ok := CodexConvergenceCarrier(context.Background(), ""); ok {
		t.Fatal("off selected a carrier")
	}
	first, err := WithCodexClientProfile(t.Context(), config.CodexHeaderDefaults{}, CodexClientVersionSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := WithCodexClientProfile(t.Context(), config.CodexHeaderDefaults{}, CodexClientVersionSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	a, b := make(http.Header), make(http.Header)
	if errApply := ApplyCodexClientProfileHeaders(first, a, "", false); errApply != nil {
		t.Fatal(errApply)
	}
	if errApply := ApplyCodexClientProfileHeaders(second, b, "", false); errApply != nil {
		t.Fatal(errApply)
	}
	if a.Get("Session_id") == "" || a.Get("Session_id") == b.Get("Session_id") {
		t.Fatal("per-request fallback session was not created")
	}
	saved := a.Get("Session_id")
	if errApply := ApplyCodexClientProfileHeaders(first, a, "", false); errApply != nil {
		t.Fatal(errApply)
	}
	if a.Get("Session_id") != saved {
		t.Fatal("prepared retry changed fallback session")
	}
}

func TestCodexClientProfileRandomFailure(t *testing.T) {
	for _, tt := range []struct {
		name   string
		random io.Reader
	}{
		{name: "short", random: strings.NewReader("short")},
		{name: "nil"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, err := withCodexClientProfileRandom(context.Background(), config.CodexHeaderDefaults{}, CodexClientVersionSnapshot{}, tt.random)
			if err != nil || codexClientProfileFromContext(ctx) == nil {
				t.Fatal("profile capture unexpectedly consumed randomness")
			}
			headers := http.Header{"Originator": {"unmodified-on-error"}}
			before := headers.Clone()
			errFirst := ApplyCodexClientProfileHeaders(ctx, headers, "", false)
			if errFirst == nil || !reflect.DeepEqual(before, headers) {
				t.Fatalf("random error = %v, headers = %v", errFirst, headers)
			}
			if errAgain := ApplyCodexClientProfileHeaders(ctx, headers, "", false); errAgain != errFirst {
				t.Fatal("prepared attempt did not retain its first random failure")
			}
		})
	}
}

type codexClientProfileCountRandom struct {
	reader io.Reader
	reads  atomic.Int32
}

func (r *codexClientProfileCountRandom) Read(buffer []byte) (int, error) {
	r.reads.Add(1)
	return r.reader.Read(buffer)
}

func TestCodexClientProfileExistingSessionNeverReadsRandom(t *testing.T) {
	for _, key := range []string{"Session_id", "session_id", "SESSION_ID"} {
		for _, websocket := range []bool{false, true} {
			random := &codexClientProfileCountRandom{reader: strings.NewReader("")}
			ctx, errCapture := withCodexClientProfileRandom(t.Context(), config.CodexHeaderDefaults{}, CodexClientVersionSnapshot{}, random)
			if errCapture != nil {
				t.Fatal(errCapture)
			}
			headers := http.Header{key: {"existing-session"}}
			for range 2 {
				if errApply := ApplyCodexClientProfileHeaders(ctx, headers, "", websocket); errApply != nil {
					t.Fatal(errApply)
				}
			}
			if random.reads.Load() != 0 || headers[key][0] != "existing-session" {
				t.Fatalf("existing session consumed randomness or changed: %s, %v", key, headers)
			}
		}
	}
}

func TestCodexClientProfileMissingSessionGeneratedOnceForPreparedAttempt(t *testing.T) {
	random := &codexClientProfileCountRandom{reader: bytes.NewReader([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15})}
	ctx, errCapture := withCodexClientProfileRandom(t.Context(), config.CodexHeaderDefaults{}, CodexClientVersionSnapshot{}, random)
	if errCapture != nil || random.reads.Load() != 0 {
		t.Fatal("profile capture consumed randomness")
	}
	var callers sync.WaitGroup
	for range 16 {
		callers.Go(func() {
			// Fresh maps model rebuilt headers of the same prepared attempt.
			headers := http.Header{"Session-Id": {"different-spelling"}, "Session_id": {"  "}}
			if errApply := ApplyCodexClientProfileHeaders(ctx, headers, "", false); errApply != nil {
				t.Error(errApply)
				return
			}
			if got := headers.Get("Session_id"); got != "00010203-0405-4607-8809-0a0b0c0d0e0f" {
				t.Errorf("fallback session = %q", got)
			}
		})
	}
	callers.Wait()
	if random.reads.Load() != 1 {
		t.Fatalf("prepared attempt consumed randomness %d times", random.reads.Load())
	}
}
