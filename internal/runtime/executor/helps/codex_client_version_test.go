package helps

import (
	"bufio"
	"bytes"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestCodexClientVersionNormalize(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"empty", "", ""},
		{"whitespace", " \t", ""},
		{"numeric", "0.159.1", "0.159.1"},
		{"tag", "rust-v0.159.1", "0.159.1"},
		{"uppercase_tag", "  RUST-V0.159.1  ", "0.159.1"},
		{"last_v", "release-v1-v0.159.1", "0.159.1"},
		{"alpha", "rust-v0.160.0-alpha.2", ""},
		{"beta", "0.160.0-BETA", ""},
		{"rc", "0.160.0rc1", ""},
		{"metadata", "0.159.1+build", ""},
		{"unknown", "current", ""},
		{"embedded_space", "0. 159.1", ""},
		{"leading_zero", "00.0159.001", "00.0159.001"},
		{"empty_segment", "1..2", ""},
		{"dot", ".", ""},
		{"trailing_dot", "1.2.", ""},
		{"unicode_digits", "０.１５９.１", ""},
		{"negative", "-1.2.3", ""},
		{"huge_part", "999999999999999999999999999.1", "999999999999999999999999999.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeCodexClientVersion(tc.input); got != tc.want {
				t.Fatalf("NormalizeCodexClientVersion(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestCodexClientVersionCompareSources(t *testing.T) {
	for _, tc := range []struct {
		name, a, b string
		want       int
	}{
		{"equal", "0.159.1", "v0.159.1", 0},
		{"higher_minor", "0.180.0", "0.159.9", 1},
		{"lower_minor", "0.9.99", "0.10.0", -1},
		{"missing_part", "1.2", "1.2.0", 0},
		{"more_parts", "1.2.0.1", "1.2", 1},
		{"empty_part", "1..2", "1.0.2", -1},
		{"only_dot", ".", "0", 0},
		{"overflow_is_zero", "999999999999999999999999999.2", "0.2", 0},
		{"leading_zeros", "00.0159.001", "0.159.1", 0},
		{"rc_rejected", "0.170rc1", "0.159.1", -1},
		{"invalid_is_zero", "newest", "0", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompareCodexClientVersions(tc.a, tc.b); got != tc.want {
				t.Fatalf("CompareCodexClientVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestCodexClientVersionRequired(t *testing.T) {
	for _, tc := range []struct {
		name, official, minimum, want string
	}{
		{"cold", "", "", "0.159.1"},
		{"cold_with_lower_minimum", "", "0.153.0", "0.159.1"},
		{"cold_with_higher_minimum", "", "0.166.0", "0.166.0"},
		{"official_wins", "0.180.0", "0.166.0", "0.180.0"},
		{"minimum_wins", "0.159.1", "0.170.0", "0.170.0"},
		{"official_can_replace_emergency_with_lower", "0.140.0", "", "0.140.0"},
		{"lower_official_with_minimum", "0.140.0", "0.153.0", "0.153.0"},
		{"normalize_sources", "rust-v0.180.0", " v0.166.0 ", "0.180.0"},
		{"invalid_official", "0.180.0-alpha.1", "0.166.0", "0.166.0"},
		{"invalid_minimum", "0.140.0", "newest", "0.140.0"},
		{"malformed_official_and_minimum", "1..2", ".", "0.159.1"},
		{"malformed_minimum_keeps_official", "0.210.0", "1.2.", "0.210.0"},
		{"equal_preserves_official_shape", "0.159.1", "0.159.1.0", "0.159.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RequiredCodexClientVersion(tc.official, tc.minimum); got != tc.want {
				t.Fatalf("RequiredCodexClientVersion(%q, %q) = %q, want %q", tc.official, tc.minimum, got, tc.want)
			}
		})
	}
}

func TestCodexClientVersionHeaderPriority(t *testing.T) {
	for _, tc := range []struct {
		name, version, agent, required string
		wantVersion, wantAgent         string
		wantSource, wantReason         string
		raised, rewritten              bool
	}{
		{"missing_both", "", "", "0.159.1", "0.159.1", "", "missing", "raised", true, false},
		{"raise_ua", "", "codex_cli_rs/0.149.1 (Mac OS; arm64)", "0.159.1", "0.159.1", "codex_cli_rs/0.159.1 (Mac OS; arm64)", "user_agent", "raised", true, true},
		{"new_ua_does_not_add_version", "", "codex_cli_rs/0.180.0", "0.159.1", "", "codex_cli_rs/0.180.0", "user_agent", "current_sufficient", false, false},
		{"high_version_keeps_old_ua", "0.180.0", "codex_cli_rs/0.149.1", "0.159.1", "0.180.0", "codex_cli_rs/0.149.1", "version", "current_sufficient", false, false},
		{"low_version_wins_over_high_ua", "0.140.0", "codex_cli_rs/0.180.0", "0.159.1", "0.159.1", "codex_cli_rs/0.159.1", "version", "raised", true, true},
		{"unknown_agent_is_replaced", "", "other-client/1.0 (custom)", "0.159.1", "0.159.1", "codex_cli_rs/0.159.1", "missing", "raised", true, true},
		{"blank_agent_is_replaced", "", " \t", "0.159.1", "0.159.1", "codex_cli_rs/0.159.1", "missing", "raised", true, true},
		{"invalid_version_can_lower_new_ua", "newest", "codex_cli_rs/0.180.0", "0.159.1", "0.159.1", "codex_cli_rs/0.159.1", "version", "raised", true, true},
		{"leading_digit_comparison", "0.170rc1", "codex_cli_rs/0.149.1", "0.159.1", "0.170rc1", "codex_cli_rs/0.149.1", "version", "current_sufficient", false, false},
		{"version_tag_is_not_normalized", "v0.180.0", "codex_cli_rs/0.149.1", "0.159.1", "v0.180.0", "codex_cli_rs/0.149.1", "version", "current_sufficient", false, false},
		{"sufficient_preserves_whitespace", " 0.180.0 ", "codex_cli_rs/0.149.1", "0.159.1", " 0.180.0 ", "codex_cli_rs/0.149.1", "version", "current_sufficient", false, false},
		{"blank_version_falls_back_to_ua", " \t", "codex_cli_rs/0.180.0", "0.159.1", " \t", "codex_cli_rs/0.180.0", "user_agent", "current_sufficient", false, false},
		{"no_requirement", "0.140.0", "client/1", "", "0.140.0", "client/1", "missing", "no_requirement", false, false},
		{"rewrite_only_first_version", "", "codex-tui/0.140.0 (codex-tui; 0.140.0)", "0.159.1", "0.159.1", "codex-tui/0.159.1 (codex-tui; 0.140.0)", "user_agent", "raised", true, true},
		{"desktop_case", "", "CoDeX DeSkToP/0.140.0 app", "0.159.1", "0.159.1", "CoDeX DeSkToP/0.159.1 app", "user_agent", "raised", true, true},
		{"rewrite_preserves_outer_whitespace", "", " codex_cli_rs/0.140.0 ", "0.159.1", "0.159.1", " codex_cli_rs/0.159.1 ", "user_agent", "raised", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := http.Header{
				"Authorization": {"Bearer synthetic"},
				"Originator":    {"preserve-originator"},
				"X-Unrelated":   {"keep", "both"},
			}
			if tc.version != "" {
				headers.Set("Version", tc.version)
			}
			if tc.agent != "" {
				headers.Set("User-Agent", tc.agent)
			}
			before := headers.Clone()
			result := ApplyCodexClientVersionHeaders(headers, tc.required, false)
			if got := headers.Get("Version"); got != tc.wantVersion {
				t.Errorf("Version = %q, want %q", got, tc.wantVersion)
			}
			if got := headers.Get("User-Agent"); got != tc.wantAgent {
				t.Errorf("User-Agent = %q, want %q", got, tc.wantAgent)
			}
			if result.Source != tc.wantSource || result.Reason != tc.wantReason || result.VersionRaised != tc.raised || result.UserAgentRewritten != tc.rewritten {
				t.Errorf("result = %+v, want source=%s reason=%s raised=%t rewritten=%t", result, tc.wantSource, tc.wantReason, tc.raised, tc.rewritten)
			}
			if result.ExpectedWebsocketUserAgent != "" || result.WebsocketUserAgentRemoved {
				t.Errorf("HTTP projection reported a websocket action: %+v", result)
			}
			for _, key := range []string{"Authorization", "Originator", "X-Unrelated"} {
				if !reflect.DeepEqual(headers.Values(key), before.Values(key)) {
					t.Errorf("unrelated header %s changed", key)
				}
			}
			if tc.version == "" && tc.wantVersion == "" {
				if _, present := headers["Version"]; present {
					t.Error("absent Version was materialized")
				}
			}
			if tc.agent == "" && tc.wantAgent == "" {
				if _, present := headers["User-Agent"]; present {
					t.Error("absent User-Agent was materialized")
				}
			}
		})
	}
}

func TestCodexClientVersionRejectsAmbiguousProductSpan(t *testing.T) {
	for _, tc := range []struct {
		name, agent, wantVersion, wantAgent string
	}{
		{"prefix_order_precedes_position", "codex-tui/0.100.0 codex_cli_rs/0.170.0", "", "codex_cli_rs/0.200.0"},
		{"only_first_same_prefix", "codex_cli_rs/0.100.0 codex_cli_rs/0.170.0", "", "codex_cli_rs/0.200.0"},
		{"invalid_first_same_prefix_is_not_skipped", "codex_cli_rs/no-version codex_cli_rs/0.170.0", "", "codex_cli_rs/0.200.0"},
		{"next_product_after_invalid_prefix", "codex_cli_rs/no-version codex-cli/0.170.0", "", "codex_cli_rs/0.200.0"},
		{"dot_span", "codex_cli_rs/. suffix", "", "codex_cli_rs/0.200.0"},
		{"unrecognized", "other/0.170.0", "", "codex_cli_rs/0.200.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexClientVersionFromUserAgent(tc.agent); got != tc.wantVersion {
				t.Errorf("parsed version = %q, want %q", got, tc.wantVersion)
			}
			if got := replaceCodexClientVersionInUserAgent(tc.agent, "0.200.0"); got != tc.wantAgent {
				t.Errorf("replaced agent = %q, want %q", got, tc.wantAgent)
			}
		})
	}
}

func TestCodexClientVersionWebsocketHeaderDeletion(t *testing.T) {
	for _, tc := range []struct {
		name, required, version, agent, wantVersion string
	}{
		{"raise_before_delete", "0.159.1", "", "codex_cli_rs/0.140.0", "0.159.1"},
		{"sufficient_ua_still_deleted", "0.159.1", "", "codex_cli_rs/0.180.0", ""},
		{"no_requirement_still_deleted", "", "custom-version", "custom-agent", "custom-version"},
		{"explicit_empty_is_deleted", "0.159.1", "", "", "0.159.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := http.Header{"User-Agent": {tc.agent}}
			if tc.version != "" {
				headers.Set("Version", tc.version)
			}
			result := ApplyCodexClientVersionHeaders(headers, tc.required, true)
			if _, exists := headers["User-Agent"]; exists {
				t.Error("User-Agent key remains in websocket handshake map")
			}
			if got := headers.Get("Version"); got != tc.wantVersion {
				t.Errorf("Version = %q, want %q", got, tc.wantVersion)
			}
			if !result.WebsocketUserAgentRemoved || result.ExpectedWebsocketUserAgent != "Go-http-client/1.1" {
				t.Errorf("websocket result = %+v", result)
			}
		})
	}
}

func TestCodexClientVersionRequestWriteDistinguishesEmptyFromDeleted(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		project    bool
	}{
		{"explicit_empty_suppresses_transport_default", "", false},
		{"deleted_uses_transport_default", "Go-http-client/1.1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, errRequest := http.NewRequest(http.MethodGet, "http://example.invalid/responses", nil)
			if errRequest != nil {
				t.Fatal(errRequest)
			}
			req.Header.Set("User-Agent", "")
			if tc.project {
				ApplyCodexClientVersionHeaders(req.Header, "0.159.1", true)
			}
			var wire bytes.Buffer
			if errWrite := req.Write(&wire); errWrite != nil {
				t.Fatal(errWrite)
			}
			received, errRead := http.ReadRequest(bufio.NewReader(&wire))
			if errRead != nil {
				t.Fatal(errRead)
			}
			defer func() {
				if errClose := received.Body.Close(); errClose != nil {
					t.Errorf("close received body: %v", errClose)
				}
			}()
			if got := received.UserAgent(); got != tc.want {
				t.Fatalf("wire User-Agent = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCodexClientVersionGorillaHandshakeWireDefault(t *testing.T) {
	observed := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observed <- r.Header.Clone()
		upgrader := websocket.Upgrader{}
		conn, errUpgrade := upgrader.Upgrade(w, r, nil)
		if errUpgrade != nil {
			t.Errorf("upgrade: %v", errUpgrade)
			return
		}
		if errClose := conn.Close(); errClose != nil {
			t.Errorf("close server websocket: %v", errClose)
		}
	}))
	defer server.Close()
	headers := http.Header{"User-Agent": {"codex_cli_rs/0.140.0"}, "Originator": {"codex_cli_rs"}}
	result := ApplyCodexClientVersionHeaders(headers, "0.159.1", true)
	dialer := websocket.Dialer{}
	conn, _, errDial := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), headers)
	if errDial != nil {
		t.Fatalf("dial: %v", errDial)
	}
	defer func() {
		if errClose := conn.Close(); errClose != nil {
			t.Errorf("close client websocket: %v", errClose)
		}
	}()
	received := <-observed
	if got := received.Get("User-Agent"); got != "Go-http-client/1.1" || got != result.ExpectedWebsocketUserAgent {
		t.Errorf("actual handshake User-Agent = %q, result = %+v", got, result)
	}
	if got := received.Get("Version"); got != "0.159.1" {
		t.Errorf("actual handshake Version = %q", got)
	}
	if got := received.Get("Originator"); got != "codex_cli_rs" {
		t.Errorf("unrelated originator changed: %q", got)
	}
}

func TestCodexClientVersionNilHeaders(t *testing.T) {
	for _, websocket := range []bool{false, true} {
		result := ApplyCodexClientVersionHeaders(nil, "0.159.1", websocket)
		if result.Reason != "no_headers" || result.VersionRaised || result.UserAgentRewritten || result.WebsocketUserAgentRemoved {
			t.Errorf("nil headers result = %+v", result)
		}
	}
}
