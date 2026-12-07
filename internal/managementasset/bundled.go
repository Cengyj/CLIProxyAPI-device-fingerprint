package managementasset

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"os"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// The panel is built from the pinned, licensed source in web/management.
// Keep default assets coupled to the backend contract instead of replacing
// local features with an independently released upstream panel.
//
//go:embed bundle/management.html
var bundledManagementHTML []byte

var bundledManagementETag = fmt.Sprintf(`"%x"`, sha256.Sum256(bundledManagementHTML))

// UsesBundledPanel preserves explicit custom repositories and static paths.
// The default panel updates with the server, without another user switch.
func UsesBundledPanel(cfg *config.Config) bool {
	if cfg == nil || strings.TrimSpace(os.Getenv("MANAGEMENT_STATIC_PATH")) != "" {
		return false
	}
	repository := strings.TrimRight(strings.TrimSpace(cfg.RemoteManagement.PanelGitHubRepository), "/")
	return repository == "" || strings.EqualFold(repository, config.DefaultPanelGitHubRepository)
}

// BundledPanel returns read-only content and a version-specific cache validator.
func BundledPanel() ([]byte, string) {
	return bundledManagementHTML, bundledManagementETag
}
