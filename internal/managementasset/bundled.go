package managementasset

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// ServingFilePath prefers the UI shipped with an image only for the default
// panel source. Explicit static paths and custom repositories retain their
// existing download and serving behavior. FilePath remains the writable cache.
func ServingFilePath(configFilePath, panelRepository string) string {
	if bundled := bundledFilePath(panelRepository); bundled != "" {
		return bundled
	}
	return FilePath(configFilePath)
}

func bundledFilePath(panelRepository string) string {
	if strings.TrimSpace(os.Getenv("MANAGEMENT_STATIC_PATH")) != "" || !usesDefaultPanelRepository(panelRepository) {
		return ""
	}
	path := strings.TrimSpace(os.Getenv("MANAGEMENT_BUNDLED_PATH"))
	if path == "" {
		return ""
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return path
}

func usesDefaultPanelRepository(repository string) bool {
	repository = strings.TrimSpace(repository)
	if repository == "" {
		return true
	}
	parsed, err := url.Parse(repository)
	if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Scheme != "https" && parsed.Scheme != "http") {
		return false
	}
	path := strings.TrimRight(parsed.Path, "/")
	switch {
	case strings.EqualFold(parsed.Host, "github.com"):
		if strings.HasSuffix(strings.ToLower(path), ".git") {
			path = path[:len(path)-4]
		}
		return strings.EqualFold(path, "/router-for-me/Cli-Proxy-API-Management-Center")
	case strings.EqualFold(parsed.Host, "api.github.com"):
		return strings.EqualFold(path, "/repos/router-for-me/Cli-Proxy-API-Management-Center") ||
			strings.EqualFold(path, "/repos/router-for-me/Cli-Proxy-API-Management-Center/releases/latest")
	default:
		return false
	}
}
