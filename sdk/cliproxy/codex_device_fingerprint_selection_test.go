package cliproxy

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func loadDeviceMemberFile(t *testing.T, h *serviceDeviceHarness, name string, doc *ojson.Doc) {
	t.Helper()
	h.authPath = filepath.Join(filepath.Dir(h.authPath), name)
	h.loadAuth(doc)
	t.Cleanup(func() { GlobalModelRegistry().UnregisterClient(name) })
}

func executeUnpinnedDeviceStream(t *testing.T, h *serviceDeviceHarness, model string) {
	t.Helper()
	opts := h.options()
	delete(opts.Metadata, coreexecutor.PinnedAuthMetadataKey)
	result, err := h.service.coreManager.ExecuteStream(t.Context(), []string{"codex"}, coreexecutor.Request{
		Model: model, Payload: []byte(reloadRequest),
	}, opts)
	if err != nil {
		t.Fatal(err)
	}
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
	}
}

func TestCodexDeviceFingerprintMemberModelSelection(t *testing.T) {
	h := newServiceDeviceHarness(t, false, "device")
	const otherModel = "gpt-6-sol"
	for _, member := range []struct{ name, alias, prefix, excluded string }{
		{"route-member.json", "A", "alpha", otherModel},
		{" route-member.json", "B", "beta", serviceDeviceModel},
	} {
		doc := reloadMemberAuth(member.alias)
		if err := doc.Set("excluded_models", []string{member.excluded}); err != nil {
			t.Fatal(err)
		}
		if err := doc.Set("prefix", member.prefix); err != nil {
			t.Fatal(err)
		}
		loadDeviceMemberFile(t, h, member.name, doc)
	}
	for _, custom := range []bool{false, true} {
		strategy := "builtin"
		if custom {
			strategy = "custom"
			// An SDK-supplied selector receives the Manager's filtered candidate list.
			h.service.coreManager.SetSelector(&struct{ coreauth.FillFirstSelector }{})
		}
		for _, route := range []struct{ prefix, model, alias, installation string }{
			{"alpha", serviceDeviceModel, "A", "2d1c341a-5607-4894-ae5e-6cf59c2e7dde"},
			{"beta", otherModel, "B", reloadMemberBID},
		} {
			t.Run(strategy+"/"+route.alias, func(t *testing.T) {
				requested := route.prefix + "/" + route.model
				executeUnpinnedDeviceStream(t, h, requested)
				capture := h.capture()
				checkReloadWire(t, requested, capture, route.alias, route.installation)
				if got := ojson.GetBytes(capture.body, "model").String(); got != route.model {
					t.Errorf("upstream model=%q for route %s", got, requested)
				}
			})
		}
	}
}

func TestCodexDeviceFingerprintMember401Refresh(t *testing.T) {
	h := newServiceDeviceHarness(t, false, "device")
	const plain, spaced = "refresh-member.json", " refresh-member.json"
	a := reloadMemberAuth("A")
	if err := a.Set("excluded_models", []string{serviceDeviceModel}); err != nil {
		t.Fatal(err)
	}
	loadDeviceMemberFile(t, h, plain, a)
	b := reloadMemberAuth("B")
	if err := b.Set("access_token", "audit-b-expired"); err != nil {
		t.Fatal(err)
	}
	if err := b.Set("refresh_token", "synthetic-old-grant"); err != nil {
		t.Fatal(err)
	}
	loadDeviceMemberFile(t, h, spaced, b)
	manager := h.service.coreManager
	beforeA, _ := manager.GetByID(plain)
	beforeB, _ := manager.GetByID(spaced)
	if beforeA == nil || beforeB == nil {
		t.Fatal("the two file-backed members were not registered")
	}

	// Rotate the selected member's on-disk grant before its file event arrives.
	// Its 401 must retry with this replacement, preserving member and installation.
	if err := os.WriteFile(h.authPath, reloadMemberAuth("B").Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	h.nextHTTPStatus.Store(http.StatusUnauthorized)
	executeUnpinnedDeviceStream(t, h, serviceDeviceModel)
	first := h.capture()
	if first.headers.Get("Authorization") != "Bearer audit-b-expired" {
		t.Fatal("the initial attempt did not use member B's old grant")
	}
	assertServiceDevice(t, first, reloadMemberBID, reloadMemberBID)
	checkReloadWire(t, "401-retry", h.capture(), "B", reloadMemberBID)
	afterA, _ := manager.GetByID(plain)
	afterB, _ := manager.GetByID(spaced)
	if afterA == nil || afterB == nil {
		t.Fatal("a member disappeared during retry")
	}
	t.Logf("REFRESH_RECORDS A_version=%d->%d verified=%t B_version=%d->%d verified=%t", beforeA.CredentialVersion, afterA.CredentialVersion, afterA.InferenceVerified, beforeB.CredentialVersion, afterB.CredentialVersion, afterB.InferenceVerified)
	if afterA.CredentialVersion != beforeA.CredentialVersion || afterA.RegistrationEpoch != beforeA.RegistrationEpoch || afterA.InferenceVerified ||
		afterB.CredentialVersion <= beforeB.CredentialVersion || afterB.RegistrationEpoch != beforeB.RegistrationEpoch || !afterB.InferenceVerified ||
		afterA.Metadata["access_token"] != "audit-a" || afterB.Metadata["access_token"] != "audit-b" {
		t.Fatal("the selected member's rotation and completion were not attributed to its registration")
	}
}

func TestCodexDeviceFingerprintMember401AfterRegistrationChange(t *testing.T) {
	for _, token := range []string{"different", "same"} {
		t.Run(token, func(t *testing.T) {
			h := newServiceDeviceHarness(t, false, "device")
			a := reloadMemberAuth("A")
			if err := a.Set("refresh_token", "synthetic-old-grant"); err != nil {
				t.Fatal(err)
			}
			h.loadAuth(a)
			manager := h.service.coreManager
			old, ok := manager.GetByID(h.authID)
			if !ok {
				t.Fatal("the first member was not registered")
			}
			exec, _ := manager.Executor("codex")
			h.nextHTTPStatus.Store(http.StatusUnauthorized)
			_, unauthorized := exec.ExecuteStream(t.Context(), old, coreexecutor.Request{Model: serviceDeviceModel, Payload: []byte(reloadRequest)}, h.options())
			if unauthorized == nil {
				t.Fatal("expected upstream rejection")
			}
			checkReloadWire(t, "before-replacement", h.capture(), "A", "2d1c341a-5607-4894-ae5e-6cf59c2e7dde")

			manager.Remove(t.Context(), old.ID)
			b := reloadMemberAuth("B")
			if token == "same" {
				if err := b.Set("access_token", "audit-a"); err != nil {
					t.Fatal(err)
				}
			}
			h.loadAuth(b)
			current, ok := manager.GetByID(h.authID)
			if !ok || current.RegistrationEpoch <= old.RegistrationEpoch {
				t.Fatal("replacement did not receive a new registration")
			}
			// Even when a same-token rejection exhausts its retry budget, an
			// old response must not reject the new registration's access token.
			_, retry := manager.RefreshAfterUnauthorized(t.Context(), old, unauthorized, token == "same")
			after, _ := manager.GetByID(h.authID)
			if after == nil {
				t.Fatal("replacement disappeared")
			}
			t.Logf("STALE_401 token=%s old_epoch=%d current_epoch=%d retry=%t marked_rejected=%t", token, old.RegistrationEpoch, current.RegistrationEpoch, retry, after.RejectedAccessToken != "")
			if retry || after.RejectedAccessToken != "" {
				t.Fatal("the previous registration's 401 reached the replacement member")
			}
		})
	}
}

func TestCodexFileCredentialLate401AfterWatcherReplacement(t *testing.T) {
	for _, reuseBearer := range []bool{true, false} {
		t.Run(fmt.Sprintf("same-bearer=%t", reuseBearer), func(t *testing.T) {
			h := newServiceDeviceHarness(t, false, "device")
			a := reloadMemberAuth("A")
			if err := a.Set("refresh_token", "synthetic-old-grant"); err != nil {
				t.Fatal(err)
			}
			h.loadAuth(a)
			manager := h.service.coreManager
			old, ok := manager.GetByID(h.authID)
			if !ok {
				t.Fatal("missing selected member")
			}
			exec, _ := manager.Executor("codex")
			h.nextHTTPStatus.Store(http.StatusUnauthorized)
			_, unauthorized := exec.ExecuteStream(t.Context(), old, coreexecutor.Request{Model: serviceDeviceModel, Payload: []byte(reloadRequest)}, h.options())
			if unauthorized == nil {
				t.Fatal("expected peer rejection")
			}
			checkReloadWire(t, "rejected-member", h.capture(), "A", "2d1c341a-5607-4894-ae5e-6cf59c2e7dde")

			b := reloadMemberAuth("B")
			alias := "B"
			if reuseBearer {
				alias = "A"
				if err := b.Set("access_token", "audit-a"); err != nil {
					t.Fatal(err)
				}
			}
			h.loadAuth(b)
			current, ok := manager.GetByID(h.authID)
			if !ok || current.RegistrationEpoch != old.RegistrationEpoch || !old.IsRetiredCodexFileCredential() {
				t.Fatal("expected a new file lifetime in the same registration epoch")
			}
			_, retry := manager.RefreshAfterUnauthorized(t.Context(), old, unauthorized, reuseBearer)
			after, _ := manager.GetByID(h.authID)
			t.Logf("late 401: epoch=%d retry=%t rejected=%t", after.RegistrationEpoch, retry, after.RejectedAccessToken != "")
			if retry || after.RejectedAccessToken != "" {
				t.Fatal("retired file rejection affected its replacement")
			}
			checkReloadWire(t, "replacement-after-late-401", h.run(t.Context(), reloadRequest), alias, reloadMemberBID)
		})
	}
}
