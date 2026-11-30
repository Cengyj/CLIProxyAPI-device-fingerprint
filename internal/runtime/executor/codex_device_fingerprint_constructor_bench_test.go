package executor

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

var constructedCodexExecutor *CodexAutoExecutor

// The service creates an auto executor on startup and on config rebinds.
// Retain the last instance to model its escape to the executor registry.
func BenchmarkCodexDeviceFingerprintExecutorConstruction(b *testing.B) {
	cfg := &config.Config{}
	b.ReportAllocs()
	for b.Loop() {
		constructedCodexExecutor = NewCodexAutoExecutor(cfg)
	}
}
