package helps

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"sync"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// PayloadFinalizer applies user rules to a fully prepared business payload.
// Each rebuilt attempt must start from the unconfigured body, not a previous result.
type PayloadFinalizer func([]byte) []byte

var (
	payloadDocProbes        sync.Map
	builtinFinalizerCodePtr = reflect.ValueOf((*preparedPayloadRules)(nil).applyFunction).Pointer()
)

// Document-aware callers can apply configured rules directly. The function
// adapter remains available for callers that wrap or invoke a byte finalizer.
type payloadRuleApplier interface {
	finalizeBytes([]byte) []byte
	finalizeDocTracked(*ojson.Doc, bool) payloadRulePaths
}

func (f PayloadFinalizer) finalizeBytes(body []byte) []byte {
	if f == nil {
		return body
	}
	return f(body)
}

type payloadRulePaths struct {
	root                 string
	overridden, filtered []string
}

type payloadDocProbe struct {
	doc        *ojson.Doc
	trackRules bool
	paths      payloadRulePaths
}

// FinalizeDoc applies the finalizer to doc in place without probing custom wrappers.
func (f PayloadFinalizer) FinalizeDoc(doc *ojson.Doc) {
	f.finalizeDocTracked(doc, false)
}

func (f PayloadFinalizer) finalizeDocTracked(doc *ojson.Doc, trackRules bool) payloadRulePaths {
	if f == nil || doc == nil {
		return payloadRulePaths{}
	}
	if reflect.ValueOf(f).Pointer() == builtinFinalizerCodePtr {
		var probeBuf [1]byte
		key := &probeBuf[0]
		probe := &payloadDocProbe{doc: doc, trackRules: trackRules}
		payloadDocProbes.Store(key, probe)
		_ = f(probeBuf[:0])
		if _, remaining := payloadDocProbes.LoadAndDelete(key); !remaining {
			return probe.paths
		}
	}
	updated := f(doc.Bytes())
	*doc = *ojson.NewDoc(updated)
	return payloadRulePaths{}
}

// NewPayloadFinalizer snapshots matching context before built-in request mutations.
func NewPayloadFinalizer(cfg *config.Config, executor, model, protocol, root string, original []byte, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, auths ...*cliproxyauth.Auth) PayloadFinalizer {
	return preparePayloadRules(cfg, executor, model, protocol, root, original, req, opts, nil, auths).applyFunction
}

// NewPayloadFinalizerWithSourceModels includes intermediate resolved model IDs
// when a provider makes a second model selection after alias resolution.
func NewPayloadFinalizerWithSourceModels(cfg *config.Config, executor, model, protocol, root string, original []byte, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, sourceModels ...string) PayloadFinalizer {
	return preparePayloadRules(cfg, executor, model, protocol, root, original, req, opts, sourceModels, nil).applyFunction
}

// WithPayloadRules snapshots the matching inputs for this attempt and carries
// the Doc rule engine directly to the final business payload.
func WithPayloadRules(ctx context.Context, cfg *config.Config, executor, model, protocol, root string, original []byte, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, auths ...*cliproxyauth.Auth) context.Context {
	rules := preparePayloadRules(cfg, executor, model, protocol, root, original, req, opts, nil, auths)
	return context.WithValue(ctx, payloadFinalizerKey{}, &payloadFinalizerState{finalize: rules})
}

// Keep only matching inputs and the selected callback alive for this attempt.
// The source bytes and headers have an independent snapshot before mutation.
type preparedPayloadRules struct {
	cfg            *config.Config
	auth           *cliproxyauth.Auth
	executor       string
	model          string
	protocol       string
	fromProtocol   string
	root           string
	requestedModel string
	requestPath    string
	headers        http.Header
	source         []byte
	sourceModels   []string
	formatCallback func(string)
}

func preparePayloadRules(cfg *config.Config, executor, model, protocol, root string, original []byte, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, sourceModels []string, auths []*cliproxyauth.Auth) *preparedPayloadRules {
	var auth *cliproxyauth.Auth
	if len(auths) > 0 {
		auth = auths[0]
	}
	formatCallback, _ := opts.Metadata[cliproxyexecutor.FinalizedResponseFormatCallbackMetadataKey].(func(string))
	return &preparedPayloadRules{
		cfg:            cfg,
		auth:           auth,
		executor:       executor,
		model:          model,
		protocol:       protocol,
		fromProtocol:   opts.SourceFormat.String(),
		root:           root,
		requestedModel: PayloadRequestedModel(opts, req.Model),
		requestPath:    PayloadRequestPath(opts),
		headers:        opts.Headers.Clone(),
		source:         append([]byte(nil), original...),
		sourceModels:   append([]string(nil), sourceModels...),
		formatCallback: formatCallback,
	}
}

func (rules *preparedPayloadRules) apply(doc *ojson.Doc, hooks payloadRuleHooks) bool {
	_, mutated := applyPayloadConfigWithTrackedPathsForExecutorAndAuthDocWithHooks(
		rules.cfg, rules.executor, rules.model, rules.protocol, rules.fromProtocol, rules.root,
		doc, rules.source, rules.requestedModel, rules.requestPath, rules.headers, rules.auth, rules.sourceModels, hooks,
	)
	if rules.formatCallback != nil {
		format := doc.Get(buildPayloadPath(rules.root, "response_format")).String()
		rules.formatCallback(strings.Clone(strings.TrimSpace(format)))
	}
	return mutated
}

func (rules *preparedPayloadRules) finalizeDocTracked(doc *ojson.Doc, trackRules bool) payloadRulePaths {
	paths := payloadRulePaths{root: rules.root}
	var hooks payloadRuleHooks
	if trackRules {
		hooks.onOverride = func(path string) { paths.overridden = append(paths.overridden, path) }
		hooks.onFilter = func(path string) { paths.filtered = append(paths.filtered, path) }
	}
	rules.apply(doc, hooks)
	return paths
}

func (rules *preparedPayloadRules) finalizeBytes(body []byte) []byte {
	doc := ojson.NewDoc(body)
	if rules.apply(doc, payloadRuleHooks{}) {
		return doc.Bytes()
	}
	return body
}

// applyFunction bridges callers that require the original byte function type.
// Its method-value wrapper has the same entry point for every rules instance.
func (rules *preparedPayloadRules) applyFunction(body []byte) []byte {
	if len(body) == 0 && cap(body) == 1 {
		if value, ok := payloadDocProbes.LoadAndDelete(&body[:1][0]); ok {
			probe := value.(*payloadDocProbe)
			probe.paths = rules.finalizeDocTracked(probe.doc, probe.trackRules)
			return nil
		}
	}
	return rules.finalizeBytes(body)
}

type payloadFinalizerKey struct{}

type payloadFinalizerState struct {
	finalize payloadRuleApplier
	mu       sync.RWMutex
	paths    payloadRulePaths
}

// WithPayloadFinalizer carries the final barrier through shared request builders.
func WithPayloadFinalizer(ctx context.Context, finalize PayloadFinalizer) context.Context {
	return context.WithValue(ctx, payloadFinalizerKey{}, &payloadFinalizerState{finalize: finalize})
}

// FinalizePayload runs immediately before serialization or transport framing.
func FinalizePayload(ctx context.Context, body []byte) []byte {
	if ctx == nil {
		return body
	}
	if state, ok := ctx.Value(payloadFinalizerKey{}).(*payloadFinalizerState); ok && state != nil && state.finalize != nil {
		return state.finalize.finalizeBytes(body)
	}
	return body
}

// FinalizePayloadDoc runs immediately before serialization or transport framing,
// mutating doc in place and recording which payload paths matched Payload.Override
// and Payload.Filter rules during this single rule-engine pass.
func FinalizePayloadDoc(ctx context.Context, doc *ojson.Doc) {
	if doc == nil || ctx == nil {
		return
	}
	if state, ok := ctx.Value(payloadFinalizerKey{}).(*payloadFinalizerState); ok && state != nil && state.finalize != nil {
		paths := state.finalize.finalizeDocTracked(doc, true)
		state.mu.Lock()
		state.paths = paths
		state.mu.Unlock()
	}
}

func payloadFinalizerPathsMatch(ctx context.Context, path string, selectOverride bool, includeAncestors bool) bool {
	if ctx == nil {
		return false
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	state, ok := ctx.Value(payloadFinalizerKey{}).(*payloadFinalizerState)
	if !ok || state == nil {
		return false
	}
	state.mu.RLock()
	root := state.paths.root
	paths := state.paths.filtered
	if selectOverride {
		paths = state.paths.overridden
	}
	state.mu.RUnlock()
	target := buildPayloadPath(root, path)
	if target == "" {
		return false
	}
	for _, recorded := range paths {
		if recorded == target || (includeAncestors && strings.HasPrefix(target, recorded+".")) {
			return true
		}
	}
	return false
}

// PayloadFiltersPath reports whether a matching Payload.Filter rule evaluated
// during the most recent FinalizePayloadDoc call on ctx targeted path (or an
// ancestor container of path) under the finalizer's configured root.
func PayloadFiltersPath(ctx context.Context, path string) bool {
	return payloadFinalizerPathsMatch(ctx, path, false, true)
}

// PayloadFiltersExactPath reports whether a matching Payload.Filter rule
// evaluated during the most recent FinalizePayloadDoc call on ctx explicitly
// targeted path (without matching ancestor containers) under the finalizer's
// configured root.
func PayloadFiltersExactPath(ctx context.Context, path string) bool {
	return payloadFinalizerPathsMatch(ctx, path, false, false)
}

// PayloadOverridesPath reports whether a matching Payload.Override or
// Payload.OverrideRaw rule evaluated during the most recent FinalizePayloadDoc
// call on ctx targeted path (or an ancestor container of path) under the
// finalizer's configured root.
func PayloadOverridesPath(ctx context.Context, path string) bool {
	return payloadFinalizerPathsMatch(ctx, path, true, true)
}
