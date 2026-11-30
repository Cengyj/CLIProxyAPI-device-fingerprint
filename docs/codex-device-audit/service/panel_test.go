//go:build linux && codexdeviceaudit

package serviceaudit

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// A human or browser drives the two configuration saves. Use the public API
// after each persisted change and wait for the real executor's wire behavior.
func TestRunningManagementPanel(t *testing.T) {
	a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), panel: true, client: &http.Client{Timeout: 10 * time.Second}}
	t.Cleanup(a.client.CloseIdleConnections)
	dir := filepath.Join(a.dir, "auth")
	check(t, os.Mkdir(dir, 0700))
	credential := object{"type": "codex", "access_token": "synthetic-one", "account_id": "workspace-a", "chatgpt_user_id": "member-one", "plan_type": "self_serve_business_prolite", "expired": "2099-01-01T00:00:00Z", "websockets": true}
	check(t, os.WriteFile(filepath.Join(dir, "selected.json"), jsonBytes(credential), 0600))
	a.config("off")
	a.start()
	defer a.stop()
	installed, err := os.ReadFile("/audit/management.html")
	check(t, err)
	res, err := a.client.Get(base + "/management.html")
	check(t, err)
	served, err := io.ReadAll(res.Body)
	check(t, err)
	check(t, res.Body.Close())
	if res.StatusCode != http.StatusOK || !bytes.Equal(installed, served) {
		t.Fatal("served management panel differs from the build")
	}
	check(t, os.WriteFile("/evidence/panel.sha256", []byte(fmt.Sprintf("%x  management.html\n", sha256.Sum256(served))), 0600))
	for _, phase := range []struct{ name, mode string }{{"initial", "off"}, {"enabled", "device"}, {"rollback", "off"}} {
		deadline := time.Now().Add(10 * time.Minute)
		for {
			data, err := os.ReadFile(filepath.Join(a.dir, "config.yaml"))
			check(t, err)
			var cfg struct {
				OAuth struct {
					Providers struct {
						Codex struct {
							Mode string `yaml:"device-fingerprint-mode"`
						}
					}
				}
			}
			check(t, yaml.Unmarshal(data, &cfg))
			if cfg.OAuth.Providers.Codex.Mode == phase.mode {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s save", phase.mode)
			}
			time.Sleep(150 * time.Millisecond)
		}
		a.mode = phase.mode
		a.ready()
		a.protocol(phase.name)
		writeJSON(t, "/evidence/stages.jsonl", object{"stage": phase.name, "effective": phase.mode})
	}
}
