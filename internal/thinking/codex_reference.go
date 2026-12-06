package thinking

import (
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// ApplyCodexReferenceThinkingDoc extracts the translated wire effort using the
// reference Codex contract. It shares canonical validation and provider output
// with the normal pipeline, but preserves input presence, spelling and types.
// Callers select this policy only after resolving regular OAuth convergence.
func ApplyCodexReferenceThinkingDoc(doc *ojson.Doc, model, fromFormat string, modelInfo *registry.ModelInfo, modelInfoResolved bool) error {
	if doc == nil {
		return nil
	}
	applier := GetProviderApplier("codex")
	if applier == nil {
		return nil
	}
	suffix := ParseSuffix(model)
	if !modelInfoResolved {
		modelInfo = registry.LookupModelInfo(suffix.ModelName, "codex")
	}
	effort := doc.Get("reasoning.effort")
	userDefined := IsUserDefinedModel(modelInfo)
	if !userDefined && modelInfo.Thinking == nil {
		if effort.Exists() {
			return doc.Delete("reasoning.effort")
		}
		return nil
	}
	var config ThinkingConfig
	if suffix.HasSuffix {
		config = parseSuffixToConfig(suffix.RawSuffix, "codex", model)
	} else if effort.Exists() {
		config = ThinkingConfig{Mode: ModeLevel, Level: ThinkingLevel(effort.String())}
		if config.Level == LevelNone {
			config = ThinkingConfig{Mode: ModeNone}
		}
	}
	if !hasThinkingConfig(config) {
		return nil
	}
	if !userDefined {
		validated, errValidate := validateConfig(config, modelInfo, strings.ToLower(strings.TrimSpace(fromFormat)), "codex", suffix.HasSuffix, true)
		if errValidate != nil {
			return errValidate
		}
		if validated == nil {
			return nil
		}
		config = *validated
		// Explicit level lists take precedence over the legacy ZeroAllowed flag.
		// Clone capabilities so this request cannot change the shared registry.
		if config.Mode == ModeNone && !HasLevel(modelInfo.Thinking.Levels, string(LevelNone)) {
			if len(modelInfo.Thinking.Levels) == 0 && !modelInfo.Thinking.ZeroAllowed && config.Level == "" {
				return doc.Delete("reasoning.effort")
			}
			if len(modelInfo.Thinking.Levels) > 0 {
				info, support := *modelInfo, *modelInfo.Thinking
				support.ZeroAllowed = false
				info.Thinking = &support
				modelInfo = &info
			}
		}
	}
	docValid := doc.Len() > 0
	_, errApply := invokeProviderApplierOnDoc(applier, doc, &docValid, config, modelInfo)
	return errApply
}
