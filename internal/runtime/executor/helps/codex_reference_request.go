package helps

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// PrepareCodexReferenceInput restores only the generic public Responses repair,
// after credential selection and before compaction, translation or user rules.
// Each retry starts from the manager's unchanged request and immutable context.
func PrepareCodexReferenceInput(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, req core.Request, opts core.Options) (context.Context, core.Request, core.Options, error) {
	mode, _ := CodexIdentityPolicy(cfg, auth, coreauth.IsCodexUseSIWCForRequest(ctx, auth, opts.Headers))
	if mode == config.CodexConvergenceOff || opts.SourceFormat != sdktranslator.FormatOpenAIResponse {
		return ctx, req, opts, nil
	}
	working, err := translatorcommon.RestoreCodexReferenceInput(ctx, req.Payload)
	if err != nil {
		return ctx, req, opts, err
	}
	if bytes.Equal(req.Payload, opts.OriginalRequest) {
		opts.OriginalRequest = working
	} else if len(opts.OriginalRequest) > 0 {
		opts.OriginalRequest, err = translatorcommon.RestoreCodexReferenceInput(ctx, opts.OriginalRequest)
		if err != nil {
			return ctx, req, opts, err
		}
	}
	req.Payload = working
	return translatorcommon.WithoutResponsesInputCompatibility(ctx), req, opts, nil
}

// WithCodexReferenceRequest selects the enabled wire contract and resets
// inherited policy on excluded authentication paths.
func WithCodexReferenceRequest(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, useSIWC bool, path translatorcommon.CodexRequestPath) (context.Context, bool) {
	mode, _ := CodexIdentityPolicy(cfg, auth, useSIWC)
	if mode == config.CodexConvergenceOff {
		if translatorcommon.CodexRequestPathFromContext(ctx) != translatorcommon.CodexOriginalRequest {
			ctx = translatorcommon.WithCodexRequestPath(ctx, translatorcommon.CodexOriginalRequest)
		}
		return ctx, false
	}
	return translatorcommon.WithCodexRequestPath(ctx, path), true
}

// TranslateCodexRequestPair prepares the working body and, when supplied
// separately, the translated source used by payload defaults. Equal inputs
// share one translation, including generated IDs and plugin normalization.
func TranslateCodexRequestPair(ctx context.Context, req core.Request, opts core.Options, to sdktranslator.Format, signatureModel string, stream, isCompat bool) ([]byte, []byte, bool, error) {
	from := opts.SourceFormat
	path := translatorcommon.CodexRequestPathFromContext(ctx)
	model := signatureModel
	working := req.Payload
	if path != translatorcommon.CodexOriginalRequest {
		// The manager has already selected the upstream model for this attempt.
		// A family inferred from the public alias is only a signature hint.
		model = thinking.ParseSuffix(req.Model).ModelName
		requested := PayloadRequestedModel(opts, "")
		if from == sdktranslator.FormatOpenAIResponse && model != "" && requested != "" && requested != req.Model {
			// Native Responses uses the body model to select image semantics.
			// Replace only the caller's routing name, before translation and
			// normalizers, preserving an after-auth plugin's independent model.
			doc := ojson.NewDoc(working)
			if field := doc.Get("model"); field.Type == ojson.String && strings.TrimSpace(field.String()) == requested {
				if err := doc.Set("model", model); err != nil {
					return nil, nil, false, fmt.Errorf("apply routed Codex model: %w", err)
				}
				working = doc.Bytes()
			}
		}
	}

	translate := func(raw []byte, target string) ([]byte, bool, error) {
		if isCompat && from == sdktranslator.FormatClaude && to == sdktranslator.FormatCodex {
			body, err := TranslateRequestReturningError(ctx, nil, nil, from, to, target, raw, stream, true)
			return body, false, err
		}
		translated := sdktranslator.TranslateRequestEnvelope(ctx, from, to, sdktranslator.RequestEnvelope{
			Format: from, Model: target, Stream: stream, Body: raw,
			PreserveFallbackModel: path == translatorcommon.CodexReferenceCompact,
		})
		return translated.Body, translated.ConfigurationUpdatesChanged, translated.Err
	}
	if len(opts.OriginalRequest) == 0 || bytes.Equal(opts.OriginalRequest, req.Payload) {
		body, changed, err := translate(working, model)
		return body, body, changed, err
	}
	original, _, _ := translate(opts.OriginalRequest, signatureModel)
	body, changed, err := translate(working, model)
	return original, body, changed, err
}

// PrepareCodexRequestModelDoc follows each selected executor's model rule.
// HTTP and compact keep a nonempty translated model; nonstream WS writes the
// base model, while native WS streaming retains its supplied model. A recognized
// thinking suffix on the selected model is local syntax, so it is consumed by
// the thinking pipeline and not sent as part of an upstream model name. Final
// user rules run afterward and may still override or remove the model.
func PrepareCodexRequestModelDoc(ctx context.Context, doc *ojson.Doc, baseModel string) {
	if doc == nil {
		return
	}
	path := translatorcommon.CodexRequestPathFromContext(ctx)
	if model := doc.Get("model"); path != translatorcommon.CodexOriginalRequest && model.Type == ojson.String && thinking.HasThinkingSuffix(model.String()) && thinking.ParseSuffix(model.String()).ModelName == baseModel {
		SetStringIfDifferentDoc(doc, "model", baseModel)
		return
	}
	switch path {
	case translatorcommon.CodexReferenceWebsocketStream:
		return
	case translatorcommon.CodexReferenceHTTP, translatorcommon.CodexReferenceCompact:
		if strings.TrimSpace(doc.Get("model").String()) != "" {
			return
		}
	}
	SetStringIfDifferentDoc(doc, "model", baseModel)
}

// PrepareCodexReferenceRequestDoc runs before payload configuration. Native WS
// streaming intentionally retains its caller budget and include representation;
// unlike the HTTP and nonstream WS paths it has no Responses sanitization pass.
func PrepareCodexReferenceRequestDoc(ctx context.Context, doc *ojson.Doc, original []byte, source sdktranslator.Format) error {
	path := translatorcommon.CodexRequestPathFromContext(ctx)
	if doc == nil || path == translatorcommon.CodexOriginalRequest {
		return nil
	}
	// The reference Chat, Claude and Gemini translators always request automatic
	// summaries, independently of effort and source visibility extensions.
	// Apply this wire default after canonical thinking and before user rules.
	if path != translatorcommon.CodexReferenceCompact && (source == sdktranslator.FormatOpenAI || source == sdktranslator.FormatClaude || source == sdktranslator.FormatGemini) {
		if errSummary := doc.Set("reasoning.summary", "auto"); errSummary != nil {
			return fmt.Errorf("set codex reference summary: %w", errSummary)
		}
	}
	if path != translatorcommon.CodexReferenceWebsocketStream {
		for _, key := range []string{"max_output_tokens", "max_completion_tokens", "max_tokens"} {
			_ = doc.Delete(key)
		}
		if _, errSize := ApplyCodexReferenceImageSizeDoc(doc); errSize != nil {
			return errSize
		}
		if _, errHistory := StripCodexReferenceImageHistoryDoc(doc); errHistory != nil {
			return errHistory
		}
	}
	if source != sdktranslator.FormatOpenAIResponse {
		return nil
	}
	client := ojson.GetBytesNoCopy(original, "include")
	if !client.IsArray() {
		return nil
	}
	merged := make([]string, 0, 4)
	seen := make(map[string]struct{}, 4)
	appendValues := func(array ojson.Result) {
		if !array.IsArray() {
			return
		}
		for _, entry := range array.Array() {
			if entry.Type != ojson.String {
				continue
			}
			value := strings.TrimSpace(entry.String())
			if _, exists := seen[value]; value == "" || exists {
				continue
			}
			seen[value] = struct{}{}
			merged = append(merged, value)
		}
	}
	appendValues(doc.Get("include"))
	before := len(merged)
	appendValues(client)
	if len(merged) != before {
		return doc.Set("include", merged)
	}
	return nil
}

// PrepareCodexReferenceInstructionsDoc preserves explicit null and empty values.
// Compact and native WS streaming do not synthesize a missing instruction field.
func PrepareCodexReferenceInstructionsDoc(ctx context.Context, doc *ojson.Doc, original []byte) {
	if doc == nil || doc.Get("instructions").Exists() {
		return
	}
	switch translatorcommon.CodexRequestPathFromContext(ctx) {
	case translatorcommon.CodexReferenceHTTP:
		var instructions []string
		if messages := ojson.GetBytesNoCopy(original, "messages"); messages.IsArray() {
			for _, message := range messages.Array() {
				if strings.EqualFold(message.Get("role").String(), "system") {
					if content := strings.TrimSpace(message.Get("content").String()); content != "" {
						instructions = append(instructions, content)
					}
				}
			}
		}
		_ = doc.Set("instructions", strings.Join(instructions, "\n"))
	case translatorcommon.CodexReferenceWebsocketExecute:
		_ = doc.Set("instructions", "")
	}
}

// PrepareCodexReferenceReasoningDoc handles wire compatibility, not ownership.
// Callers enforce account/history boundaries before this function. A ciphertext
// prefix is not authorization or cryptographic validation; only the upstream can
// decrypt it. Custom destinations keep their own reasoning representation.
func PrepareCodexReferenceReasoningDoc(doc *ojson.Doc, baseURL string) error {
	if doc == nil {
		return nil
	}
	target, errParse := url.Parse(strings.TrimSpace(baseURL))
	if errParse != nil {
		return nil
	}
	chatGPT := strings.TrimSpace(baseURL) == "" || strings.EqualFold(target.Hostname(), "chatgpt.com")
	if !chatGPT && !strings.EqualFold(target.Hostname(), "api.openai.com") {
		return nil
	}
	input := doc.Get("input")
	if !input.IsArray() {
		return nil
	}
	items := input.Array()
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item.Get("type").String() != "reasoning" {
			continue
		}
		path := fmt.Sprintf("input.%d", i)
		ciphertext := item.Get("encrypted_content")
		if chatGPT && ciphertext.Type == ojson.String && ciphertext.String() != "" && !strings.HasPrefix(ciphertext.String(), "gAAAA") {
			if errDelete := doc.Delete(path); errDelete != nil {
				return fmt.Errorf("drop foreign codex reasoning: %w", errDelete)
			}
			continue
		}
		if content := item.Get("content"); content.IsArray() && len(content.Array()) > 0 {
			if errDelete := doc.Delete(path + ".content"); errDelete != nil {
				return fmt.Errorf("remove codex visible reasoning content: %w", errDelete)
			}
		}
	}
	return nil
}
