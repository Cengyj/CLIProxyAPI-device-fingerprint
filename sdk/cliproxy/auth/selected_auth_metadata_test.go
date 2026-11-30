package auth

import (
	"slices"
	"testing"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestPublishSelectedAuthMetadataIncludesStableIndex(t *testing.T) {
	auth := &Auth{
		ID:       "auth-1",
		Provider: "codex",
		FileName: "auth-1.json",
	}
	selectedAuthID := ""
	selectedAuthIndex := ""
	meta := map[string]any{
		cliproxyexecutor.SelectedAuthCallbackMetadataKey: func(authID string) {
			selectedAuthID = authID
		},
		cliproxyexecutor.SelectedAuthIndexCallbackMetadataKey: func(authIndex string) {
			selectedAuthIndex = authIndex
		},
	}

	publishSelectedAuthMetadata(meta, auth, false)

	if selectedAuthID != auth.ID {
		t.Fatalf("selected auth ID = %q, want %q", selectedAuthID, auth.ID)
	}
	if selectedAuthIndex == "" || selectedAuthIndex != auth.Index {
		t.Fatalf("selected auth index = %q, want %q", selectedAuthIndex, auth.Index)
	}
	if got := meta[cliproxyexecutor.SelectedAuthMetadataKey]; got != auth.ID {
		t.Fatalf("selected auth metadata = %#v, want %q", got, auth.ID)
	}
	if got := meta[cliproxyexecutor.SelectedAuthIndexMetadataKey]; got != auth.Index {
		t.Fatalf("selected auth index metadata = %#v, want %q", got, auth.Index)
	}
}

func TestCodexDeviceFingerprintRegisteredSelectionMetadata(t *testing.T) {
	const plain = "member.json"
	const spaced = " " + plain
	for _, tc := range []struct {
		name         string
		registered   bool
		wantID       string
		wantExcluded []string
	}{
		{"SDK", false, plain, []string{plain}},
		{"selected registration", true, spaced, []string{spaced, plain}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := map[string]any{cliproxyexecutor.PinnedAuthMetadataKey: spaced, ExcludedAuthIDsMetadataKey: []string{plain, spaced}}
			if tc.registered {
				meta[cliproxyexecutor.RegisteredAuthIDsMetadataKey] = true
			}
			if got := pinnedAuthIDFromMetadata(meta); got != tc.wantID {
				t.Errorf("pin = %q, want %q", got, tc.wantID)
			}
			if got := homeExcludedAuthIDsFromMetadata(meta); !slices.Equal(got, tc.wantExcluded) {
				t.Errorf("excluded = %q, want %q", got, tc.wantExcluded)
			}
		})
	}
	for _, tc := range []struct {
		name, provider string
		home           bool
		want           string
	}{
		{"local", "codex", false, spaced}, {"Home", "codex", true, plain}, {"other provider", "other", false, plain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var callbackID string
			meta := map[string]any{cliproxyexecutor.SelectedAuthCallbackMetadataKey: func(id string) { callbackID = id }}
			got := publishSelectedAuthMetadata(meta, &Auth{ID: spaced, Provider: tc.provider}, tc.home)
			if got != tc.want || callbackID != tc.want || meta[cliproxyexecutor.SelectedAuthMetadataKey] != tc.want {
				t.Fatalf("published = %q, callback = %q, metadata = %q, want %q", got, callbackID, meta[cliproxyexecutor.SelectedAuthMetadataKey], tc.want)
			}
		})
	}
}
