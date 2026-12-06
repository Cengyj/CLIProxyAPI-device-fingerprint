package helps

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

const (
	codexOfficialReleaseURL  = "https://api.github.com/repos/openai/codex/releases/latest"
	codexManifestBaseURL     = "https://chatgpt.com/backend-api/codex"
	codexManifestVersion     = "0.180.0"
	codexVersionRefresh      = 30 * time.Minute
	codexVersionRetry        = 5 * time.Minute
	codexVersionBodyLimit    = 1 << 20
	codexVersionCandidates   = 3
	CodexImageCarrierDefault = "gpt-5.5"
)

// CodexClientVersionInput describes an eligible authentication branch, not an
// additional feature switch. Mixed credentials can supply their outer OAuth
// branch even when non-Codex clients use their nested SIWC credentials.
type CodexClientVersionInput struct {
	Auth    *coreauth.Auth
	UseSIWC bool
}

// CodexClientVersionSourceOptions provides embedding and deterministic test
// dependencies. These are not persisted configuration or operator switches.
// Fetchers must honor context cancellation and must not retain mutable inputs.
type CodexClientVersionSourceOptions struct {
	FetchRelease      func(context.Context, *config.Config) (string, error)
	FetchManifest     func(context.Context, *config.Config, *coreauth.Auth, string) ([]byte, error)
	WithAuthTransport func(context.Context, *coreauth.Auth) context.Context
	// Current readers fence results before asynchronous notifications are consumed.
	// They must be short, read-only and must not re-enter this source.
	CurrentAuth   func(string) (*coreauth.Auth, bool)
	CurrentConfig func() *config.Config
	Now           func() time.Time
	Wait          func(context.Context, time.Duration) bool
}

// CodexClientVersionDiagnostics contains no credential secrets or raw errors.
type CodexClientVersionDiagnostics struct {
	Generation        uint64
	Active            bool
	OfficialFetchedAt time.Time
	ManifestFetchedAt time.Time
	ReleaseStatus     string
	ManifestStatus    string
	ManifestAuthID    string
}

// CodexClientVersionSnapshot is immutable. Maps and slices stay private; a
// request can retain one snapshot for its entire payload/header preparation.
type CodexClientVersionSnapshot struct {
	official   string
	minimums   map[string]string
	candidates []string
	diagnostic CodexClientVersionDiagnostics
}

func (s CodexClientVersionSnapshot) Official() string { return s.official }

func (s CodexClientVersionSnapshot) Minimum(model string) string {
	return s.minimums[strings.ToLower(strings.TrimSpace(model))]
}

func (s CodexClientVersionSnapshot) Required(model string) string {
	return RequiredCodexClientVersion(s.official, s.Minimum(model))
}

func (s CodexClientVersionSnapshot) Candidates() []string { return slices.Clone(s.candidates) }

func (s CodexClientVersionSnapshot) Diagnostics() CodexClientVersionDiagnostics { return s.diagnostic }

// Carrier follows the reference's explicit override, preferred manifest model,
// first usable manifest entry, and cold-cache fallback order. This list must not
// be used to grant model access or replace account-scoped routing decisions.
func (s CodexClientVersionSnapshot) Carrier(override string) string {
	if override = strings.TrimSpace(override); override != "" {
		return override
	}
	for _, candidate := range s.candidates {
		if strings.EqualFold(candidate, CodexImageCarrierDefault) {
			return candidate
		}
	}
	if len(s.candidates) != 0 {
		return s.candidates[0]
	}
	return CodexImageCarrierDefault
}

// CodexClientVersionSource owns two independent provider-level discovery loops. It never
// writes credentials, changes routing, or learns a client profile. Construction
// and an off-only Reconcile start no goroutine, timer, or network request.
type CodexClientVersionSource struct {
	mu         sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	opts       CodexClientVersionSourceOptions
	generation uint64
	closed     bool
	job        *codexVersionJob
	wg         sync.WaitGroup
	snapshot   atomic.Pointer[CodexClientVersionSnapshot]
}

type codexVersionJob struct {
	ctx         context.Context
	cancel      context.CancelFunc
	configOwner *config.Config
	cfg         *config.Config
	auths       []*coreauth.Auth
	identities  [][32]byte
	// Protected by the source mutex. A release update interrupts only a
	// scheduled manifest wait, never its in-flight request.
	manifestWaitCancel context.CancelFunc
}

func NewCodexClientVersionSource(ctx context.Context, opts CodexClientVersionSourceOptions) *CodexClientVersionSource {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &CodexClientVersionSource{ctx: ctx, cancel: cancel, opts: opts}
	if s.opts.Now == nil {
		s.opts.Now = time.Now
	}
	if s.opts.Wait == nil {
		s.opts.Wait = waitCodexVersionRefresh
	}
	if s.opts.FetchRelease == nil {
		s.opts.FetchRelease = fetchCodexOfficialRelease
	}
	if s.opts.FetchManifest == nil {
		s.opts.FetchManifest = s.fetchManifest
	}
	s.snapshot.Store(&CodexClientVersionSnapshot{diagnostic: CodexClientVersionDiagnostics{
		ReleaseStatus: "unfetched", ManifestStatus: "unfetched",
	}})
	return s
}

func (s *CodexClientVersionSource) Snapshot() CodexClientVersionSnapshot {
	if s == nil {
		return CodexClientVersionSnapshot{}
	}
	if snapshot := s.snapshot.Load(); snapshot != nil {
		return *snapshot
	}
	return CodexClientVersionSnapshot{}
}

// Reconcile consumes one immutable service view. The owner must increase
// generation for every material config/auth change and serialize its view
// capture; older generations cannot re-enable work after a newer off/delete.
// A repeated current view retains the worker and its refresh schedule.
func (s *CodexClientVersionSource) Reconcile(generation uint64, cfg *config.Config, inputs []CodexClientVersionInput) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil || generation < s.generation {
		return
	}
	auths, identities := codexVersionInputs(cfg, inputs)
	if s.job != nil && generation == s.generation &&
		(s.job.configOwner != cfg || !slices.Equal(s.job.identities, identities)) {
		return
	}
	s.generation = generation
	if s.job != nil && s.job.configOwner == cfg && slices.Equal(s.job.identities, identities) {
		s.publishActivityLocked(true)
		return
	}
	s.cancelJobLocked()
	if len(auths) == 0 {
		s.publishActivityLocked(false)
		return
	}
	jobCtx, cancel := context.WithCancel(s.ctx)
	job := &codexVersionJob{ctx: jobCtx, cancel: cancel, configOwner: cfg, auths: auths, identities: identities}
	if cfg != nil {
		job.cfg = cfg.CloneForRuntime()
	}
	s.job = job
	s.publishActivityLocked(true)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer job.cancel()
		s.run(job)
		s.mu.Lock()
		if s.job == job {
			s.job = nil
			s.publishActivityLocked(false)
		}
		s.mu.Unlock()
	}()
}

// Invalidate fences and cancels old work at configuration commit, before the
// slower runtime reconciliation can publish the new eligible credential set.
func (s *CodexClientVersionSource) Invalidate(generation uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || generation < s.generation {
		return
	}
	s.generation = generation
	s.cancelJobLocked()
	s.publishActivityLocked(false)
}

// InvalidateAuth cancels a changed selected credential synchronously without
// restarting a newer job for the duplicate hook/watch notification of the same
// change. Publication independently rechecks the manager's current snapshot.
func (s *CodexClientVersionSource) InvalidateAuth(generation uint64, authID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || generation < s.generation {
		return
	}
	s.generation = generation
	if s.job != nil {
		for i, captured := range s.job.auths {
			if captured.ID != authID {
				continue
			}
			if !s.currentAuthMatches(s.job, i) {
				s.cancelJobLocked()
			}
			break
		}
	}
	s.publishActivityLocked(s.job != nil)
}

// Stop prevents future reconciliation, cancels requests and timers, and waits
// for their owners. No timeout is imposed on an established HTTP connection;
// request cancellation comes from lifecycle changes or the service context.
func (s *CodexClientVersionSource) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.cancel()
	s.cancelJobLocked()
	s.publishActivityLocked(false)
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *CodexClientVersionSource) cancelJobLocked() {
	if s.job != nil {
		s.job.cancel()
		s.job = nil
	}
}

func (s *CodexClientVersionSource) publishActivityLocked(active bool) {
	next := s.Snapshot()
	next.diagnostic.Generation = s.generation
	next.diagnostic.Active = active
	s.snapshot.Store(&next)
}

func codexVersionInputs(cfg *config.Config, inputs []CodexClientVersionInput) ([]*coreauth.Auth, [][32]byte) {
	var auths []*coreauth.Auth
	for _, input := range inputs {
		if codexVersionInputEligible(cfg, input.Auth, input.UseSIWC) {
			auths = append(auths, input.Auth.Clone())
		}
	}
	// Match the reference background discovery order and attempt bound: use
	// existing health state, then stable ID order within each health group.
	slices.SortFunc(auths, func(a, b *coreauth.Auth) int {
		if a.Unavailable != b.Unavailable {
			if a.Unavailable {
				return 1
			}
			return -1
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(auths) > codexVersionCandidates {
		auths = auths[:codexVersionCandidates]
	}
	identities := make([][32]byte, 0, len(auths))
	for _, auth := range auths {
		identities = append(identities, codexVersionAuthIdentity(cfg, auth))
	}
	return auths, identities
}

func codexVersionInputEligible(cfg *config.Config, auth *coreauth.Auth, useSIWC bool) bool {
	mode, _ := coreauth.CodexConvergencePolicy(cfg, auth, useSIWC)
	return mode != config.CodexConvergenceOff && !auth.Disabled && auth.Status != coreauth.StatusDisabled &&
		strings.TrimSpace(auth.ID) != "" && codexVersionMetadata(auth, "access_token") != ""
}

func codexVersionAuthIdentity(cfg *config.Config, auth *coreauth.Auth) [32]byte {
	mode, _ := coreauth.CodexConvergencePolicy(cfg, auth, false)
	_, user := coreauth.CodexMetadataSubject(auth)
	// A credential version is not a long-lived account identity. Here it is
	// only part of the cancellation fence for this discovery request.
	identity, _ := json.Marshal(struct {
		ID, Token, Account, User, Base, Proxy string
		Epoch, Version                        uint64
		Mode                                  config.CodexConvergenceMode
		Pool                                  *coreauth.ProxyConnectionPoolOverride
	}{auth.ID, codexVersionMetadata(auth, "access_token"), codexVersionAccount(auth), user, auth.Attributes["base_url"], auth.ProxyURL, auth.RegistrationEpoch, auth.CredentialVersion, mode, auth.ProxyConnectionPool})
	return sha256.Sum256(identity)
}

func (s *CodexClientVersionSource) run(job *codexVersionJob) {
	var workers sync.WaitGroup
	workers.Go(func() {
		defer job.cancel()
		s.runRelease(job)
	})
	workers.Go(func() {
		defer job.cancel()
		s.runManifest(job)
	})
	workers.Wait()
}

func (s *CodexClientVersionSource) runRelease(job *codexVersionJob) {
	snapshot := s.Snapshot()
	nextRelease := snapshot.diagnostic.OfficialFetchedAt.Add(codexVersionRefresh)
	if snapshot.official == "" {
		nextRelease = time.Time{}
	}
	for job.ctx.Err() == nil {
		if delay := nextRelease.Sub(s.opts.Now()); delay > 0 && !s.opts.Wait(job.ctx, delay) {
			return
		}
		if job.ctx.Err() != nil {
			return
		}
		tag, errFetch := s.opts.FetchRelease(job.ctx, job.cfg)
		version := NormalizeCodexClientVersion(tag)
		status := "ready"
		if errFetch != nil {
			status = "fetch_failed"
		} else if version == "" {
			status = "invalid_release"
		}
		if !s.publish(job, func(next *CodexClientVersionSnapshot) {
			oldQuery := codexVersionManifestClient(job.cfg, next.official)
			next.diagnostic.ReleaseStatus = status
			if status == "ready" {
				if next.official == "" || CompareCodexClientVersions(version, next.official) >= 0 {
					next.official = version
				}
				next.diagnostic.OfficialFetchedAt = s.opts.Now()
			}
			if oldQuery != codexVersionManifestClient(job.cfg, next.official) && job.manifestWaitCancel != nil {
				job.manifestWaitCancel()
			}
		}) {
			return
		}
		nextRelease = s.opts.Now().Add(codexVersionRefresh)
		if status != "ready" {
			nextRelease = s.opts.Now().Add(codexVersionRetry)
		}
	}
}

func (s *CodexClientVersionSource) runManifest(job *codexVersionJob) {
	for job.ctx.Err() == nil {
		status := "fetch_failed"
		version := codexVersionManifestClient(job.cfg, s.Snapshot().official)
		for _, auth := range job.auths {
			if job.ctx.Err() != nil {
				return
			}
			body, errFetch := s.opts.FetchManifest(job.ctx, job.cfg, auth, version)
			if errFetch != nil {
				continue
			}
			models, minimums, errParse := parseCodexVersionManifest(body)
			if errParse != nil {
				status = "invalid_manifest"
				continue
			}
			status = "ready"
			if !s.publish(job, func(next *CodexClientVersionSnapshot) {
				next.minimums = maps.Clone(next.minimums)
				if next.minimums == nil {
					next.minimums = make(map[string]string)
				}
				for model, minimum := range minimums {
					if old := next.minimums[model]; old == "" || CompareCodexClientVersions(minimum, old) >= 0 {
						next.minimums[model] = minimum
					}
				}
				next.candidates = codexVersionCarrierCandidates(models)
				next.diagnostic.ManifestFetchedAt = s.opts.Now()
				next.diagnostic.ManifestAuthID = auth.ID
				next.diagnostic.ManifestStatus = "ready"
			}) {
				return
			}
			break
		}
		if status != "ready" && !s.publish(job, func(next *CodexClientVersionSnapshot) { next.diagnostic.ManifestStatus = status }) {
			return
		}
		delay := codexVersionRefresh
		if status != "ready" {
			delay = codexVersionRetry
		}
		if !s.waitManifest(job, delay, version) {
			return
		}
	}
}

// A changed release wakes a sleeping manifest loop. While a fetch is active,
// version changes coalesce into one subsequent query using the latest value.
// No extra fetch goroutine or established-connection timeout is introduced.
func (s *CodexClientVersionSource) waitManifest(job *codexVersionJob, delay time.Duration, queriedVersion string) bool {
	s.mu.Lock()
	if s.job != job || job.ctx.Err() != nil {
		s.mu.Unlock()
		return false
	}
	if codexVersionManifestClient(job.cfg, s.Snapshot().official) != queriedVersion {
		s.mu.Unlock()
		return true
	}
	waitCtx, cancel := context.WithCancel(job.ctx)
	job.manifestWaitCancel = cancel
	s.mu.Unlock()
	ready := s.opts.Wait(waitCtx, delay)
	s.mu.Lock()
	job.manifestWaitCancel = nil
	changed := codexVersionManifestClient(job.cfg, s.Snapshot().official) != queriedVersion
	active := s.job == job && job.ctx.Err() == nil
	s.mu.Unlock()
	cancel()
	return active && (ready || changed)
}

func (s *CodexClientVersionSource) publish(job *codexVersionJob, update func(*CodexClientVersionSnapshot)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.job != job || job.ctx.Err() != nil {
		return false
	}
	if s.opts.CurrentConfig != nil && s.opts.CurrentConfig() != job.configOwner {
		return false
	}
	if s.opts.CurrentAuth != nil {
		for i := range job.auths {
			if !s.currentAuthMatches(job, i) {
				return false
			}
		}
	}
	next := s.Snapshot()
	update(&next)
	next.diagnostic.Generation = s.generation
	s.snapshot.Store(&next)
	return true
}

func (s *CodexClientVersionSource) currentAuthMatches(job *codexVersionJob, index int) bool {
	if s.opts.CurrentAuth == nil {
		return false
	}
	current, found := s.opts.CurrentAuth(job.auths[index].ID)
	return found && codexVersionInputEligible(job.cfg, current, false) && codexVersionAuthIdentity(job.cfg, current) == job.identities[index]
}

func waitCodexVersionRefresh(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func codexVersionMetadata(auth *coreauth.Auth, key string) string {
	value, _ := auth.Metadata[key].(string)
	return strings.TrimSpace(value)
}

func codexVersionAccount(auth *coreauth.Auth) string {
	// Discovery uses the same trusted metadata precedence as device identity.
	// Keep its existing attribute fallback when no metadata account is present.
	if account, _ := coreauth.CodexMetadataSubject(auth); account != "" {
		return account
	}
	return strings.TrimSpace(auth.Attributes["account_id"])
}

func codexVersionManifestClient(cfg *config.Config, official string) string {
	candidate := ""
	if cfg != nil {
		// Discovery uses the same selected product bundle as model requests. A
		// conflicting preset must not influence discovery after its outbound
		// bundle has fallen back. Resolution is pure and never reads this source.
		profile := ResolveCodexStaticClientProfile(cfg.CodexHeaderDefaults)
		if version := profile.Version; version != "" {
			// Configuration precedence is independent of version validity. The
			// reference compares a nonempty Version by leading numeric segments;
			// it neither normalizes it as a release tag nor falls back to the UA.
			candidate = version
		} else if version := codexClientVersionFromUserAgent(profile.UserAgent); !strings.HasPrefix(version, "0.118") {
			candidate = version
		}
	}
	if official != "" && compareCodexClientVersionParts(official, candidate, true) > 0 {
		candidate = official
	}
	if candidate == "" || compareCodexClientVersionParts(candidate, codexManifestVersion, true) < 0 {
		return codexManifestVersion
	}
	return candidate
}

func fetchCodexOfficialRelease(ctx context.Context, cfg *config.Config) (string, error) {
	req, errNew := http.NewRequestWithContext(ctx, http.MethodGet, codexOfficialReleaseURL, nil)
	if errNew != nil {
		return "", errNew
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "clirelay")
	body, errRead := readCodexVersionResponse(NewProxyAwareHTTPClient(ctx, cfg, nil, 0), req)
	if errRead != nil {
		return "", errRead
	}
	var release struct {
		TagName    string `json:"tag_name"`
		Prerelease bool   `json:"prerelease"`
	}
	if errParse := json.Unmarshal(body, &release); errParse != nil {
		return "", fmt.Errorf("codex client version: invalid release response: %w", errParse)
	}
	if release.Prerelease {
		return "", nil
	}
	return release.TagName, nil
}

func (s *CodexClientVersionSource) fetchManifest(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, version string) ([]byte, error) {
	if s.opts.WithAuthTransport != nil {
		ctx = s.opts.WithAuthTransport(ctx, auth)
	}
	endpoint, manifest := codexVersionModelsURL(auth.Attributes["base_url"], version)
	if !manifest {
		return nil, errors.New("codex client version: non-manifest OAuth base")
	}
	req, errNew := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if errNew != nil {
		return nil, errNew
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+codexVersionMetadata(auth, "access_token"))
	req.Header.Set("Originator", "codex_cli_rs")
	req.Header.Set("Version", version)
	req.Header.Set("User-Agent", "codex_cli_rs/"+version)
	if account := codexVersionAccount(auth); account != "" {
		req.Header.Set("Chatgpt-Account-Id", account)
	}
	return readCodexVersionResponse(NewProxyAwareHTTPClient(ctx, cfg, auth, 0), req)
}

func codexVersionModelsURL(baseURL, version string) (string, bool) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = codexManifestBaseURL
	}
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, "/models") || strings.Contains(lower, "/models?") {
		return base, strings.Contains(lower, "backend-api/codex") || strings.Contains(lower, "chatgpt.com")
	}
	if strings.Contains(lower, "backend-api/codex") || strings.Contains(lower, "chatgpt.com") {
		if strings.HasSuffix(lower, "/backend-api") {
			base += "/codex"
		}
		return base + "/models?client_version=" + url.QueryEscape(version), true
	}
	return base + "/models", strings.Contains(lower, "codex")
}

func readCodexVersionResponse(client *http.Client, req *http.Request) ([]byte, error) {
	resp, errSend := client.Do(req)
	if errSend != nil {
		return nil, errSend
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			log.WithField("component", "codex_client_version").Debug("failed to close source response")
		}
	}()
	body, errRead := io.ReadAll(io.LimitReader(resp.Body, codexVersionBodyLimit+1))
	if errRead != nil {
		return nil, errRead
	}
	if len(body) > codexVersionBodyLimit {
		return nil, errors.New("codex client version: response exceeds 1 MiB")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("codex client version: upstream status %d", resp.StatusCode)
	}
	return body, nil
}

func parseCodexVersionManifest(body []byte) ([]string, map[string]string, error) {
	// Matching typed fields preserves the reference's all-or-nothing type check.
	// Its loose walker never publishes discovery minima or carrier candidates.
	type entry struct {
		ID, Slug, Name string
		DisplayName    string `json:"display_name"`
		Title, Object  string
		OwnedBy        string `json:"owned_by"`
		Created        int64
		Description    string
		Minimum        string          `json:"minimal_client_version"`
		Reasoning      json.RawMessage `json:"supported_reasoning_levels"`
		Window         json.RawMessage `json:"context_window"`
	}
	var payload struct {
		Data   []entry
		Models []entry
		Items  []entry
	}
	if errParse := json.Unmarshal(body, &payload); errParse != nil {
		if errArray := json.Unmarshal(body, &payload.Data); errArray != nil {
			return nil, nil, errors.New("codex client version: unrecognised typed manifest")
		}
	}
	entries := payload.Data
	if len(entries) == 0 {
		entries = payload.Models
	}
	if len(entries) == 0 {
		entries = payload.Items
	}
	models := make([]string, 0, len(entries))
	minimums := make(map[string]string)
	seen := make(map[string]bool)
	for _, item := range entries {
		id := strings.TrimSpace(item.Slug)
		if id == "" {
			id = strings.TrimSpace(item.ID)
		}
		if id == "" {
			id = strings.TrimSpace(item.Name)
		}
		key := strings.ToLower(id)
		if id == "" || seen[key] {
			continue
		}
		seen[key] = true
		models = append(models, id)
		if minimum := NormalizeCodexClientVersion(item.Minimum); minimum != "" {
			minimums[key] = minimum
		}
	}
	if len(models) == 0 {
		return nil, nil, errors.New("codex client version: empty typed manifest")
	}
	return models, minimums, nil
}

func codexVersionCarrierCandidates(models []string) []string {
	candidates := make([]string, 0, len(models))
	for _, model := range models {
		lower := strings.ToLower(strings.TrimSpace(model))
		if lower == "" || strings.Contains(lower, "spark") || strings.Contains(lower, "auto-review") {
			continue
		}
		candidates = append(candidates, strings.TrimSpace(model))
	}
	return candidates
}
