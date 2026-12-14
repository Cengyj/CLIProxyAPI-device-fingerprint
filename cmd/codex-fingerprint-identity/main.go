// Command codex-fingerprint-identity inspects and explicitly resets a local
// Codex OAuth fingerprint identity. It never prints seed or token material.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

func run(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("codex-fingerprint-identity", flag.ContinueOnError)
	flags.SetOutput(out)
	path := flags.String("file", "", "absolute path to a local Codex OAuth credential JSON file")
	action := flags.String("action", "status", "status or reset")
	expected := flags.String("expected-generation", "", "generation from status; required for reset")
	if errParse := flags.Parse(args); errParse != nil {
		return errParse
	}
	if strings.TrimSpace(*path) == "" || len(flags.Args()) != 0 {
		return fmt.Errorf("provide --file /absolute/path/to/codex-auth.json")
	}
	switch *action {
	case "status":
	case "reset":
		if errReset := codex.ResetFingerprintFileIfGeneration(context.Background(), *path, *expected); errReset != nil {
			return errReset
		}
	default:
		return fmt.Errorf("action must be status or reset")
	}
	identity, errRead := codex.ReadFingerprintFileIdentity(*path)
	if errRead != nil {
		return errRead
	}
	result := struct {
		Ready                bool   `json:"ready"`
		Mode                 string `json:"mode_without_global_config"`
		Generation           string `json:"generation"`
		AlgorithmVersion     int    `json:"algorithm_version"`
		InstallationOverride bool   `json:"installation_override"`
	}{true, string(identity.Mode), identity.Generation, identity.AlgorithmVersion, identity.InstallationID != ""}
	raw, errMarshal := json.Marshal(result)
	if errMarshal != nil {
		return fmt.Errorf("encode identity status: %w", errMarshal)
	}
	if _, errWrite := fmt.Fprintln(out, string(raw)); errWrite != nil {
		return fmt.Errorf("write identity status: %w", errWrite)
	}
	return nil
}

func main() {
	if errRun := run(os.Args[1:], os.Stdout); errRun != nil {
		_, _ = fmt.Fprintln(os.Stderr, "codex-fingerprint-identity:", errRun)
		os.Exit(1)
	}
}
