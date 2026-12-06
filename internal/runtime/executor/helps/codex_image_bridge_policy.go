package helps

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// CodexConvergenceImageModel resolves the optional model selector. The effective
// convergence mode alone enables the bridge; obsolete enable flags are ignored.
// Dirty external metadata falls back to the reference default image model.
func CodexConvergenceImageModel(auth *cliproxyauth.Auth) string {
	if auth != nil && auth.Metadata != nil {
		if model, errModel := config.ParseCodexImageBridgeModel(auth.Metadata[config.CodexImageModelMetadataKey]); errModel == nil && model != "" {
			return model
		}
	}
	return "gpt-image-2"
}
