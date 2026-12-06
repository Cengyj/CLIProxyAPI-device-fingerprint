package helps

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexReferenceServiceTierPolicySources(t *testing.T) {
	for _, tc := range []struct {
		name       string
		attributes map[string]string
		metadata   map[string]any
		want       string
	}{
		{name: "absent"},
		{name: "canonical attribute", attributes: map[string]string{"codex_service_tier": " FAST "}, want: "fast"},
		{name: "canonical metadata", metadata: map[string]any{"codex_service_tier": " UltraFast "}, want: "ultrafast"},
		{name: "attribute beats same metadata", attributes: map[string]string{"codex_service_tier": "priority"}, metadata: map[string]any{"codex_service_tier": "flex"}, want: "priority"},
		{name: "first key metadata beats second attribute", attributes: map[string]string{"service_tier": "priority"}, metadata: map[string]any{"codex_service_tier": "flex"}, want: "flex"},
		{name: "second metadata beats third attribute", attributes: map[string]string{"codex-service-tier": "priority"}, metadata: map[string]any{"service_tier": "pass"}, want: "pass"},
		{name: "blank attribute uses same metadata", attributes: map[string]string{"codex_service_tier": " \t"}, metadata: map[string]any{"codex_service_tier": "drop"}, want: "drop"},
		{name: "blank canonical uses second", attributes: map[string]string{"codex_service_tier": "", "service_tier": " FLEX "}, metadata: map[string]any{"codex_service_tier": " "}, want: "flex"},
		{name: "third key", metadata: map[string]any{"codex-service-tier": "DEFAULT"}, want: "default"},
		{name: "unknown first shadows lower valid", attributes: map[string]string{"codex_service_tier": "unknown", "service_tier": "priority"}, want: "unknown"},
		{name: "nonstring metadata skipped", metadata: map[string]any{"codex_service_tier": 1, "service_tier": "pass"}, want: "pass"},
		{name: "null metadata skipped", metadata: map[string]any{"codex_service_tier": nil, "codex-service-tier": "flex"}, want: "flex"},
		{name: "object metadata skipped", metadata: map[string]any{"codex_service_tier": map[string]any{"tier": "priority"}, "service_tier": "drop"}, want: "drop"},
		{name: "keys are case sensitive", attributes: map[string]string{"Codex_Service_Tier": "priority"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveCodexReferenceServiceTierPolicy(tc.attributes, tc.metadata); got != tc.want {
				t.Fatalf("policy = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCodexReferenceServiceTierVectors(t *testing.T) {
	for _, tc := range []struct {
		name, policy, original, prepared, want string
	}{
		{name: "default drops", prepared: `"priority"`},
		{name: "auto drops", policy: "auto", original: `"priority"`, prepared: `"ultrafast"`},
		{name: "explicit default drops", policy: "default", prepared: `"flex"`},
		{name: "drop drops", policy: "drop", prepared: `"ultrafast"`},
		{name: "unknown drops", policy: "unsupported", prepared: `"priority"`},
		{name: "force priority", policy: "priority", original: `"ultrafast"`, prepared: `"flex"`, want: "priority"},
		{name: "force fast alias", policy: " FAST ", want: "priority"},
		{name: "force ultrafast", policy: "ultrafast", original: `"flex"`, want: "ultrafast"},
		{name: "force flex", policy: "flex", prepared: `null`, want: "flex"},
		{name: "force overwrites wrong type", policy: "priority", prepared: `{"tier":"flex"}`, want: "priority"},
		{name: "pass original priority", policy: "pass", original: `"priority"`, prepared: `"flex"`, want: "priority"},
		{name: "pass original fast", policy: "pass", original: `" FAST "`, want: "priority"},
		{name: "pass original ultrafast", policy: "pass", original: `" UltraFast "`, prepared: `"priority"`, want: "ultrafast"},
		{name: "pass original flex", policy: "pass", original: `"FLEX"`, want: "flex"},
		{name: "pass original auto", policy: "pass", original: `"auto"`, want: "auto"},
		{name: "pass original default", policy: "pass", original: `"default"`, want: "default"},
		{name: "pass original scale", policy: "pass", original: `"scale"`, want: "scale"},
		{name: "pass absent uses body", policy: "pass", prepared: `" ULTRAFAST "`, want: "ultrafast"},
		{name: "pass empty uses body", policy: "pass", original: `""`, prepared: `"fast"`, want: "priority"},
		{name: "pass whitespace uses body", policy: "pass", original: `" \t"`, prepared: `"flex"`, want: "flex"},
		{name: "pass null uses body", policy: "pass", original: `null`, prepared: `"scale"`, want: "scale"},
		{name: "pass invalid source blocks fallback", policy: "pass", original: `"turbo"`, prepared: `"priority"`},
		{name: "pass number blocks fallback", policy: "pass", original: `0`, prepared: `"priority"`},
		{name: "pass true blocks fallback", policy: "pass", original: `true`, prepared: `"priority"`},
		{name: "pass false blocks fallback", policy: "pass", original: `false`, prepared: `"priority"`},
		{name: "pass array blocks fallback", policy: "pass", original: `["priority"]`, prepared: `"priority"`},
		{name: "pass object blocks fallback", policy: "pass", original: `{"tier":"priority"}`, prepared: `"priority"`},
		{name: "pass unsupported body drops", policy: "pass", prepared: `"standard"`},
		{name: "pass null body drops", policy: "pass", prepared: `null`},
		{name: "pass wrong type body drops", policy: "pass", prepared: `false`},
		{name: "pass absent remains absent", policy: "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const other = `{"model":"gpt-5.5","input":[{"content":"service_tier=priority"}],"client_metadata":{"service_tier":"nested"},"tools":[{"type":"function","name":"lookup","parameters":{"service_tier":"tool"}}]}`
			doc := ojson.NewDocString(other)
			if tc.prepared != "" {
				if errSet := doc.SetRaw("service_tier", tc.prepared); errSet != nil {
					t.Fatal(errSet)
				}
			}
			if errApply := ApplyCodexReferenceServiceTierDoc(doc, ojson.Parse(tc.original), tc.policy); errApply != nil {
				t.Fatal(errApply)
			}
			got := doc.Get("service_tier")
			if got.String() != tc.want || got.Exists() != (tc.want != "") || (tc.want != "" && got.Type != ojson.String) {
				t.Fatalf("tier = %s, want string %q or absent", got.Raw, tc.want)
			}
			for _, field := range []string{"model", "input", "client_metadata", "tools"} {
				if got := doc.Get(field).Raw; got != ojson.Get(other, field).Raw {
					t.Fatalf("unrelated field %s changed: %s", field, got)
				}
			}
		})
	}
	if errApply := ApplyCodexReferenceServiceTierDoc(nil, ojson.Result{}, "priority"); errApply != nil {
		t.Fatal(errApply)
	}
}

func TestCodexReferenceServiceTierDefensiveDuplicateRewrite(t *testing.T) {
	for _, policy := range []string{"priority", "pass", "drop", ""} {
		t.Run("policy="+policy, func(t *testing.T) {
			doc := ojson.NewDocString(`{"service_tier":"flex","keep":{"service_tier":"nested"},"\u0073ervice_tier":"hidden"}`)
			if errApply := ApplyCodexReferenceServiceTierDoc(doc, ojson.Parse(`"fast"`), policy); errApply != nil {
				t.Fatal(errApply)
			}
			count := 0
			ojson.ParseBytes(doc.Bytes()).ForEach(func(key, value ojson.Result) bool {
				if key.String() == "service_tier" {
					count++
					if value.String() != "priority" {
						t.Errorf("remaining tier = %s, want priority", value.Raw)
					}
				}
				return true
			})
			wantCount := 0
			if policy == "priority" || policy == "pass" {
				wantCount = 1
			}
			if count != wantCount || doc.Get("keep.service_tier").String() != "nested" {
				t.Fatalf("duplicate rewrite = %s, want %d top-level tier", doc.String(), wantCount)
			}
		})
	}
}

func TestCodexReferenceRoutingHintVectors(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{name: "priority", body: `{"model":"gpt-5.5","service_tier":"priority"}`, want: "model=gpt-5.5;tier=priority"},
		{name: "ultrafast", body: `{"model":"gpt-6.1-sol","service_tier":"ultrafast"}`, want: "model=gpt-6.1-sol;tier=ultrafast"},
		{name: "flex", body: `{"model":" gpt-5.5 ","service_tier":"flex"}`, want: "model=gpt-5.5;tier=flex"},
		{name: "auto omitted", body: `{"model":"gpt-5.5","service_tier":"auto"}`, want: "model=gpt-5.5"},
		{name: "default omitted", body: `{"model":"gpt-5.5","service_tier":"default"}`, want: "model=gpt-5.5"},
		{name: "scale omitted", body: `{"model":"gpt-5.5","service_tier":"scale"}`, want: "model=gpt-5.5"},
		{name: "fast alias not normalized late", body: `{"model":"gpt-5.5","service_tier":"fast"}`, want: "model=gpt-5.5"},
		{name: "uppercase tier not normalized late", body: `{"model":"gpt-5.5","service_tier":"PRIORITY"}`, want: "model=gpt-5.5"},
		{name: "padded tier not normalized late", body: `{"model":"gpt-5.5","service_tier":" priority "}`, want: "model=gpt-5.5"},
		{name: "unknown tier omitted", body: `{"model":"gpt-5.5","service_tier":"turbo"}`, want: "model=gpt-5.5"},
		{name: "numeric tier omitted", body: `{"model":"gpt-5.5","service_tier":1}`, want: "model=gpt-5.5"},
		{name: "null tier omitted", body: `{"model":"gpt-5.5","service_tier":null}`, want: "model=gpt-5.5"},
		{name: "array tier omitted", body: `{"model":"gpt-5.5","service_tier":["flex"]}`, want: "model=gpt-5.5"},
		{name: "object tier omitted", body: `{"model":"gpt-5.5","service_tier":{"value":"flex"}}`, want: "model=gpt-5.5"},
		{name: "missing model", body: `{"service_tier":"priority"}`},
		{name: "null model", body: `{"model":null}`},
		{name: "empty model", body: `{"model":" \t "}`},
		{name: "semicolon injection", body: `{"model":"gpt-5.5;tier=priority"}`},
		{name: "equals injection", body: `{"model":"gpt=5.5"}`},
		{name: "embedded CR LF", body: `{"model":"gpt\r\nInjected: value"}`},
		{name: "embedded NUL", body: `{"model":"gpt\u0000x"}`},
		{name: "embedded DEL", body: `{"model":"gpt\u007fx"}`},
		{name: "edge whitespace follows trim", body: `{"model":"\r\ngpt-5.5\t"}`, want: "model=gpt-5.5"},
		{name: "interior HTAB is valid header value", body: `{"model":"gpt\t5.5"}`, want: "model=gpt\t5.5"},
		{name: "non ASCII header bytes allowed", body: `{"model":"模型"}`, want: "model=模型"},
		{name: "numeric model matches reference string conversion", body: `{"model":123}`, want: "model=123"},
		{name: "boolean model matches reference string conversion", body: `{"model":true}`, want: "model=true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := ojson.NewDocString(tc.body)
			headers := http.Header{"x-codex-routing-hint": {"client"}, "X-Codex-Routing-Hint": {"operator"}, "X-CODEX-ROUTING-HINT": {"model"}, "X-Keep": {"one", "two"}}
			ApplyCodexReferenceRoutingHintDoc(headers, doc)
			if got := headers.Get("X-Codex-Routing-Hint"); got != tc.want {
				t.Fatalf("hint = %q, want %q", got, tc.want)
			}
			for name := range headers {
				if strings.EqualFold(name, "X-Codex-Routing-Hint") && name != "X-Codex-Routing-Hint" {
					t.Fatalf("stale variant left: %s", name)
				}
			}
			if !reflect.DeepEqual(headers["X-Keep"], []string{"one", "two"}) || doc.String() != tc.body {
				t.Fatalf("hint changed unrelated header or final payload: %v, %s", headers, doc.String())
			}
		})
	}
	ApplyCodexReferenceRoutingHintDoc(nil, nil)
	headers := http.Header{"x-codex-routing-hint": {"stale"}}
	ApplyCodexReferenceRoutingHintDoc(headers, nil)
	if len(headers) != 0 {
		t.Fatalf("missing final document retained stale hint: %v", headers)
	}
}

func TestCodexReferenceServiceTierFinalPayloadPriority(t *testing.T) {
	for _, tc := range []struct {
		name, policy, finalTier, finalModel, wantTier, wantHint string
		removeTier, removeModel                                 bool
	}{
		{name: "override after default drop", policy: "", finalTier: "ultrafast", wantTier: "ultrafast", wantHint: "model=gpt-5.5;tier=ultrafast"},
		{name: "delete after forced priority", policy: "priority", removeTier: true, wantHint: "model=gpt-5.5"},
		{name: "user nonstandard tier retained", policy: "priority", finalTier: "TURBO", wantTier: "TURBO", wantHint: "model=gpt-5.5"},
		{name: "final model owns hint", policy: "flex", finalModel: "gpt-final", wantTier: "flex", wantHint: "model=gpt-final;tier=flex"},
		{name: "deleted model no hint", policy: "priority", removeModel: true, wantTier: "priority"},
		{name: "unsafe final model no hint", policy: "priority", finalModel: "bad;tier=flex", wantTier: "priority"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := ojson.NewDocString(`{"model":"gpt-5.5","input":"keep"}`)
			if errApply := ApplyCodexReferenceServiceTierDoc(doc, ojson.Result{}, tc.policy); errApply != nil {
				t.Fatal(errApply)
			}
			cfg := &config.Config{}
			params := map[string]any{}
			if tc.finalTier != "" {
				params["service_tier"] = tc.finalTier
			}
			if tc.finalModel != "" {
				params["model"] = tc.finalModel
			}
			cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: params}}
			var removed []string
			if tc.removeTier {
				removed = append(removed, "service_tier")
			}
			if tc.removeModel {
				removed = append(removed, "model")
			}
			cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: removed}}
			ApplyPayloadConfigWithRootDoc(cfg, "gpt-5.5", "codex", "", doc, nil, "gpt-5.5", "/v1/responses")
			headers := make(http.Header)
			ApplyCodexReferenceRoutingHintDoc(headers, doc)
			if got := doc.Get("service_tier"); got.String() != tc.wantTier || got.Exists() != (tc.wantTier != "") {
				t.Fatalf("final user tier = %s, want %q", got.Raw, tc.wantTier)
			}
			if got := headers.Get("X-Codex-Routing-Hint"); got != tc.wantHint {
				t.Fatalf("hint = %q, want %q", got, tc.wantHint)
			}
		})
	}
}
