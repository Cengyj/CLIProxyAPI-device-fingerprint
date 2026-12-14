package helps

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/MoeForge/moego/ojson"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// NormalizeCodexMinimumOutputBudgetDoc raises only exact positive integers below
// the backend minimum. Fractional tokens must never round into valid budgets.
func NormalizeCodexMinimumOutputBudgetDoc(doc *ojson.Doc, minimum int) {
	if doc == nil || minimum <= 1 {
		return
	}
	value := doc.Get("max_output_tokens")
	if value.Type == ojson.Number {
		if tokens, ok := exactPositiveOutputBudget(value.Raw); ok && tokens < int64(minimum) {
			_ = doc.Set("max_output_tokens", minimum)
		}
	}
}

// ValidateCodexTranslatedOutputBudgetDoc validates legacy numeric budgets after
// user payload rules. Native Responses max_output_tokens and Interactions retain
// upstream validation. Filtering or overriding a budget can repair its source.
func ValidateCodexTranslatedOutputBudgetDoc(doc *ojson.Doc, source []byte, from sdktranslator.Format) error {
	if doc == nil || !hasTranslatedNumericOutputBudget(source, from) {
		return nil
	}
	value := doc.Get("max_output_tokens")
	if !value.Exists() || value.Type == ojson.Null {
		return nil
	}
	if value.Type == ojson.Number {
		if _, ok := exactPositiveOutputBudget(value.Raw); ok {
			return nil
		}
	}
	// Claude permits zero for cache prewarming; this Codex bridge cannot provide
	// that operation. Report the unsupported conversion instead of generating.
	if strings.EqualFold(strings.TrimSpace(from.String()), sdktranslator.FormatClaude.String()) && value.Type == ojson.Number {
		mantissa := strings.SplitN(strings.ToLower(value.Raw), "e", 2)[0]
		if strings.Trim(mantissa, "-0.") == "" {
			return errors.New("max_tokens=0 cache prewarming is not supported by the Codex Messages bridge; use a positive integer output budget")
		}
	}
	return fmt.Errorf("max_output_tokens translated from %s must be an integer from 1 through 9223372036854775807", from)
}

func hasTranslatedNumericOutputBudget(source []byte, from sdktranslator.Format) bool {
	root := ojson.ParseBytes(source)
	var candidates []ojson.Result
	switch strings.ToLower(strings.TrimSpace(from.String())) {
	case sdktranslator.FormatOpenAI.String():
		candidates = []ojson.Result{root.Get("max_completion_tokens"), root.Get("max_tokens"), root.Get("max_output_tokens")}
	case sdktranslator.FormatOpenAIResponse.String():
		if value := root.Get("max_output_tokens"); value.Exists() && value.Type != ojson.Null {
			return false
		}
		candidates = []ojson.Result{root.Get("max_completion_tokens"), root.Get("max_tokens")}
	case sdktranslator.FormatClaude.String():
		value := root.Get("max_tokens")
		if !value.Exists() {
			value = root.Get("max_output_tokens")
		}
		return value.Type == ojson.Number
	case sdktranslator.FormatGemini.String():
		generation := root.Get("generationConfig")
		if !generation.Exists() {
			generation = root.Get("generation_config")
		}
		candidates = []ojson.Result{generation.Get("maxOutputTokens"), generation.Get("max_output_tokens"), root.Get("maxOutputTokens"), root.Get("max_output_tokens"), root.Get("max_tokens")}
	}
	for _, value := range candidates {
		if value.Type == ojson.Number {
			return true
		}
	}
	return false
}

func exactPositiveOutputBudget(raw string) (int64, bool) {
	if raw == "" || raw[0] == '-' {
		return 0, false
	}
	mantissa := raw
	var exponent int64
	if index := strings.IndexAny(raw, "eE"); index >= 0 {
		mantissa = raw[:index]
		var errExponent error
		exponent, errExponent = strconv.ParseInt(raw[index+1:], 10, 64)
		if errExponent != nil {
			return 0, false
		}
	}
	// Bound exponent arithmetic and allocation by the input token length.
	bound := int64(len(raw)) + 19
	if exponent > bound || exponent < -bound {
		return 0, false
	}
	integer, fraction := mantissa, ""
	if index := strings.IndexByte(mantissa, '.'); index >= 0 {
		integer, fraction = mantissa[:index], mantissa[index+1:]
	}
	digits := strings.TrimLeft(integer+fraction, "0")
	if digits == "" {
		return 0, false
	}
	for index := range digits {
		if digits[index] < '0' || digits[index] > '9' {
			return 0, false
		}
	}
	significant := strings.TrimRight(digits, "0")
	scale := exponent - int64(len(fraction)) + int64(len(digits)-len(significant))
	if scale < 0 || int64(len(significant))+scale > 19 {
		return 0, false
	}
	tokens, errTokens := strconv.ParseInt(significant+strings.Repeat("0", int(scale)), 10, 64)
	return tokens, errTokens == nil && tokens > 0
}
