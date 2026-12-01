package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	log "github.com/sirupsen/logrus"
)

type codexWebsocketSessionStore struct {
	mu               sync.Mutex
	sessions         map[string]*codexWebsocketSession
	ephemeralDevices map[*codexWebsocketSession]codexWebsocketAuthOwner
}

var globalCodexWebsocketSessionStore = &codexWebsocketSessionStore{
	sessions: make(map[string]*codexWebsocketSession),
}

type websocketConnectionCloser struct {
	conn *websocket.Conn
	once sync.Once
	err  error
}

func newWebsocketConnectionCloser(conn *websocket.Conn) *websocketConnectionCloser {
	if conn == nil {
		return nil
	}
	return &websocketConnectionCloser{conn: conn}
}

func (c *websocketConnectionCloser) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	c.once.Do(func() {
		c.err = c.conn.Close()
	})
	return c.err
}

type codexWebsocketSession struct {
	sessionInstructions helps.CodexInstructionChain
	sessionID           string
	// Under store.mu, counts standalone summaries sharing a temporary entry.
	// A websocket request or disconnect subscriber retains it by clearing the count.
	compactionRefs int

	reqMu sync.Mutex

	connMu sync.Mutex
	// recoverTransport (under connMu): the current turn belongs to a downstream websocket,
	// so a transport loss ends the turn but not the downstream socket.
	recoverTransport           bool
	turnContext                context.Context // attempt context of the current downstream turn
	conn                       *websocket.Conn
	connCloser                 *websocketConnectionCloser
	wsURL                      string
	authID                     string
	proxyURL                   string
	useSIWC                    bool
	device                     codexWebsocketDeviceSnapshot // guarded by connMu
	rootReceipts               []codexResponseRoot          // bounded, guarded by connMu
	multipleRoots              bool
	lastHandshakeDeviceEnabled bool // survives transport loss until the next successful handshake
	lastHandshakeEpoch         uint64
	lastHandshakeManager       weak.Pointer[cliproxyauth.Manager]
	deviceRetired              bool
	pendingDeviceDials         map[*codexWebsocketDeviceDial]struct{}
	connCfg                    *config.Config
	hasConnCfg                 bool
	multiAgentV2OptimizedConn  *websocket.Conn
	lifecycleBindMu            sync.Mutex
	lifecycle                  cliproxyexecutor.ExecutionLifecycle
	lifecycleModel             string

	writeMu sync.Mutex

	activeMu           sync.Mutex
	activeConn         *websocket.Conn
	activeCh           chan codexWebsocketRead
	activeDone         <-chan struct{}
	activeCancel       context.CancelFunc
	activeRegistration codexWebsocketRegistration // current request's selection, guarded by activeMu
	activeReadBudget   *codexWebsocketReadBudget
	terminalConn       *websocket.Conn
	terminalErr        error

	responseStateConn *websocket.Conn
	terminalResponses codexTerminalHistory
	// activeResponseID is the newest response known to run, or to have run,
	// on responseStateConn. The read loop sets it on response.created and on
	// the terminal event of that same response, before the payload is
	// delivered downstream. activeResponseTerminal then tells an interrupt
	// snapshot that the turn already ended even while its read channel is
	// still awaiting teardown. A duplex socket may also reject a queued
	// create while another response runs; only the matching id ends the
	// active response. An empty id means no response.created was seen yet.
	activeResponseID       string
	activeResponseTerminal bool

	readerConn *websocket.Conn

	upstreamDisconnectOnce    sync.Once
	upstreamDisconnectCh      chan error
	upstreamDisconnectErrMu   sync.RWMutex
	upstreamDisconnectErrConn *websocket.Conn
	upstreamDisconnectErr     error

	lastEventMu   sync.Mutex
	lastEventConn *websocket.Conn
	lastEventType string
}

// codexWebsocketDeviceSnapshot belongs to one physical connection. Identity
// observes final payload/header rules; policy remains immutable for controls.
type codexWebsocketDeviceSnapshot struct {
	codexWebsocketRegistration
	policy   helps.CodexDevicePolicy
	identity helps.CodexDeviceIdentity
	codexWebsocketConversation
	awaitingFirstFrame bool // belongs to the physical connection, guarded by connMu
}

// Conversation identity is separate from the file registration and final wire
// identity. The socket retains only stable fields for its control frames.
type codexWebsocketConversation struct {
	callerScope    string
	root           helps.CodexSessionRoot
	callScoped     bool
	protectHistory bool
	sessionIDs     helps.CodexDeviceSessionIDs
}

type codexWebsocketRegistration struct {
	fileDone            <-chan struct{} // Closed when this selected Codex file lifecycle is retired.
	authID              string
	registrationEpoch   uint64
	registrationChecker cliproxyexecutor.WebsocketRegistrationChecker
}

type codexWebsocketAuthOwner struct {
	authID  string
	epoch   uint64
	manager weak.Pointer[cliproxyauth.Manager]
}

// An unversioned SDK credential uses the existing ID-only removal contract.
func (o codexWebsocketAuthOwner) includes(other codexWebsocketAuthOwner) bool {
	var unknown weak.Pointer[cliproxyauth.Manager]
	return (o.manager == unknown || other.manager == unknown || o.manager == other.manager) &&
		o.authID == other.authID && (o.epoch == 0 || other.epoch <= o.epoch)
}

type codexWebsocketDeviceDial struct {
	owner  codexWebsocketAuthOwner
	cancel context.CancelCauseFunc
}

// Keep the actual selected record cancellable before its handshake is committed.
// Normal executor calls serialize dials per session; competing dials each own
// an entry only until DialContext returns and this attempt finishes binding.
func (s *codexWebsocketSession) startDeviceDial(ctx context.Context, owner codexWebsocketAuthOwner) (context.Context, func(), error) {
	s.connMu.Lock()
	if s.deviceRetired {
		s.connMu.Unlock()
		return nil, nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancelCause(ctx)
	dial := &codexWebsocketDeviceDial{owner: owner, cancel: cancel}
	if s.pendingDeviceDials == nil {
		s.pendingDeviceDials = make(map[*codexWebsocketDeviceDial]struct{})
	}
	s.pendingDeviceDials[dial] = struct{}{}
	s.connMu.Unlock()

	return ctx, func() {
		s.connMu.Lock()
		delete(s.pendingDeviceDials, dial)
		if len(s.pendingDeviceDials) == 0 {
			s.pendingDeviceDials = nil
		}
		s.connMu.Unlock()
		cancel(nil)
	}, nil
}

// Registration owns the authenticated socket independently of its public device
// ID. Manager keys are exact and an epoch changes when a record is registered again.
func newCodexWebsocketDeviceSnapshot(policy helps.CodexDevicePolicy, identity helps.CodexDeviceIdentity, auth *cliproxyauth.Auth) codexWebsocketDeviceSnapshot {
	snapshot := codexWebsocketDeviceSnapshot{policy: policy, identity: identity}
	if policy.Enabled && auth != nil {
		snapshot.authID = auth.ID
		snapshot.registrationEpoch = auth.RegistrationEpoch
		snapshot.fileDone = auth.CodexFileCredentialDone()
	}
	return snapshot
}

func (d codexWebsocketRegistration) sameRegistration(other codexWebsocketRegistration) bool {
	// SDK callers may use a freshly synthesized record before registering it.
	// Its epoch is unknown. Socket reuse also checks the subject and wire identity.
	issuer, otherIssuer := d.manager(), other.manager()
	return (d.fileDone == nil || other.fileDone == nil || d.fileDone == other.fileDone) &&
		(issuer == nil || otherIssuer == nil || issuer == otherIssuer) &&
		d.authID == other.authID && (d.registrationEpoch == 0 || other.registrationEpoch == 0 || d.registrationEpoch == other.registrationEpoch)
}

// Business frames cannot change the mode established by the physical handshake.
func (d codexWebsocketDeviceSnapshot) sameOwnerAndMode(other codexWebsocketDeviceSnapshot) bool {
	if d.root != (helps.CodexSessionRoot{}) && other.root != (helps.CodexSessionRoot{}) {
		if d.callerScope != other.callerScope || d.callerScope == "" && d.root != other.root {
			return false
		}
	}
	return d.policy.Mode == other.policy.Mode && d.sameRegistration(other.codexWebsocketRegistration)
}

func (d codexWebsocketDeviceSnapshot) compatibleHandshake(other codexWebsocketDeviceSnapshot) bool {
	return d.sameOwnerAndMode(other) && d.identity.CompatibleHandshake(other.identity)
}

// A local Manager owns its own epoch sequence. Other SDK checkers can be
// non-comparable values and provide live checks without declaring a namespace.
func (d codexWebsocketRegistration) manager() *cliproxyauth.Manager {
	manager, _ := d.registrationChecker.(*cliproxyauth.Manager)
	return manager
}

func (d codexWebsocketRegistration) authOwner() codexWebsocketAuthOwner {
	return codexWebsocketAuthOwner{authID: d.authID, epoch: d.registrationEpoch, manager: weak.Make(d.manager())}
}

func (d codexWebsocketRegistration) fileRetired() bool {
	select {
	case <-d.fileDone:
		return true
	default:
		return false
	}
}

func (d codexWebsocketRegistration) registrationCurrent() bool {
	if d.fileRetired() {
		return false
	}
	return d.registrationChecker == nil || d.registrationEpoch == 0 || d.registrationChecker.WebsocketRegistrationCurrent(d.authID, d.registrationEpoch)
}

// Controls have no ordinary payload rules. Prefer the one effective final UUID
// represented on the connection; ambiguous administrator values are checked
// against the final control fields and may require a full replay.
func (d codexWebsocketDeviceSnapshot) controlPolicy() helps.CodexDevicePolicy {
	policy := d.policy
	if id, ok := d.identity.EffectiveID(); ok {
		policy.ID = id
	}
	return policy
}

func (s *codexWebsocketSession) deviceForConn(conn *websocket.Conn) (codexWebsocketDeviceSnapshot, bool) {
	if s == nil || conn == nil {
		return codexWebsocketDeviceSnapshot{}, false
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	return s.device, s.conn == conn && (!s.device.policy.Enabled || !s.deviceRetired)
}

// A standalone HTTP summary may retire the selected registration's existing
// socket. It has no physical connection of its own.
func (s *codexWebsocketSession) compactionConn(auth *cliproxyauth.Auth, checker cliproxyexecutor.WebsocketRegistrationChecker) *websocket.Conn {
	if s == nil {
		return nil
	}
	s.connMu.Lock()
	conn, protected, owner := s.conn, s.device.policy.Enabled, s.device.codexWebsocketRegistration
	s.connMu.Unlock()
	if conn == nil || !protected {
		return conn
	}
	if auth == nil {
		return nil
	}
	selected := codexWebsocketRegistration{authID: auth.ID, registrationEpoch: auth.RegistrationEpoch, registrationChecker: checker, fileDone: auth.CodexFileCredentialDone()}
	if !owner.sameRegistration(selected) || !s.registrationsCurrent(conn, selected) {
		return nil
	}
	return conn
}

// A reused socket still belongs to the registration that established its 101.
// Independent SDK callbacks must both approve a send. The normal Manager path
// can verify its exact record once. No session state lock spans a callback.
func (s *codexWebsocketSession) registrationsCurrent(conn *websocket.Conn, requested codexWebsocketRegistration) bool {
	if s == nil || conn == nil || !requested.registrationCurrent() {
		return false
	}
	s.connMu.Lock()
	owner := s.device.codexWebsocketRegistration
	live := s.conn == conn && !s.deviceRetired
	s.connMu.Unlock()
	if !live || owner.fileRetired() {
		return false
	}
	if m := requested.manager(); m != nil && m == owner.manager() && requested.authID == owner.authID && requested.registrationEpoch == owner.registrationEpoch {
		return true
	}
	return owner.registrationCurrent()
}

func (s *codexWebsocketSession) lastHandshakeUsedDevice() bool {
	if s == nil {
		return false
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	return s.lastHandshakeDeviceEnabled
}

// Caller holds connMu. Until the first frame starts, only the 101 is bound.
func (s *codexWebsocketSession) acceptsDeviceHandshake(device codexWebsocketDeviceSnapshot) bool {
	if !s.device.awaitingFirstFrame {
		return s.device.compatibleHandshake(device)
	}
	return s.device.sameOwnerAndMode(device) && s.device.identity.AcceptsFirstFrame(device.identity)
}

func (s *codexWebsocketSession) bindDevice(conn *websocket.Conn, device codexWebsocketDeviceSnapshot) bool {
	if s == nil || conn == nil {
		return false
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	// With convergence disabled on both sides, leave transport-loss handling
	// to the existing write/read path rather than introducing a replay error.
	if !s.device.policy.Enabled && !device.policy.Enabled {
		return true
	}
	if s.deviceRetired || s.conn != conn || !s.device.sameOwnerAndMode(device) {
		return false
	}
	if s.device.awaitingFirstFrame {
		if !s.device.identity.AcceptsFirstFrame(device.identity) {
			return false
		}
		s.device.awaitingFirstFrame = false
		s.rootReceipts = nil
		s.multipleRoots = false
	} else if !s.device.identity.Compatible(device.identity) {
		return false
	}
	if s.device.fileDone == nil {
		s.device.fileDone = device.fileDone
	}
	if s.device.registrationChecker == nil && device.registrationChecker != nil {
		s.device.registrationChecker = device.registrationChecker
		s.lastHandshakeManager = weak.Make(device.manager())
	}
	if s.device.registrationEpoch == 0 {
		s.device.registrationEpoch = device.registrationEpoch
		s.lastHandshakeEpoch = device.registrationEpoch
	}
	s.device.identity = s.device.identity.Merge(device.identity)
	return true
}

// The existing per-connection response ledger proves membership even for
// older responses. Most sockets have a single root. When final rules or full
// mode permit several roots, retain the most recent exact associations.
type codexResponseRoot struct {
	id   string
	root helps.CodexSessionRoot
}

func (s *codexWebsocketSession) rememberResponseRoot(conn *websocket.Conn, id string, root helps.CodexSessionRoot) {
	if id == "" || root == (helps.CodexSessionRoot{}) {
		return
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.conn != conn {
		return
	}
	if root != s.device.root {
		s.multipleRoots = true
	}
	if n := len(s.rootReceipts); n != 0 && s.rootReceipts[n-1].id == id {
		return
	}
	const limit = 64
	if len(s.rootReceipts) == limit {
		copy(s.rootReceipts, s.rootReceipts[1:])
		s.rootReceipts = s.rootReceipts[:limit-1]
	}
	s.rootReceipts = append(s.rootReceipts, codexResponseRoot{strings.Clone(id), root})
}

func (s *codexWebsocketSession) continuationRoot(parent, caller string) (helps.CodexSessionRoot, bool) {
	if s == nil || caller == "" {
		return helps.CodexSessionRoot{}, false
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.conn == nil || s.device.awaitingFirstFrame || s.deviceRetired || s.device.callerScope != caller {
		return helps.CodexSessionRoot{}, false
	}
	// An implicit response.append on the required socket continues its latest
	// observed response. No independent request calls this path without a parent.
	if parent == "" {
		if n := len(s.rootReceipts); n != 0 {
			return s.rootReceipts[n-1].root, true
		}
		return helps.CodexSessionRoot{}, false
	}
	if root, ok := s.receivedRootLocked(parent); ok {
		return root, true
	}
	if !s.multipleRoots {
		s.activeMu.Lock()
		defer s.activeMu.Unlock()
		ended := s.terminalResponses.contains(parent)
		if s.responseStateConn == s.conn && (ended || parent == s.activeResponseID) {
			return s.device.root, s.device.root != (helps.CodexSessionRoot{})
		}
	}
	return helps.CodexSessionRoot{}, false
}

// After bounded history loses an ID, a miss cannot authorize an incremental
// request on this physical connection, including installation-only mode.
func (s *codexWebsocketSession) responseHistoryExpired(parent string) bool {
	if s == nil || parent == "" {
		return false
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.conn == nil {
		return false
	}
	if _, known := s.receivedRootLocked(parent); known {
		return false
	}
	s.activeMu.Lock()
	defer s.activeMu.Unlock()
	return s.responseStateConn == s.conn && s.terminalResponses.incomplete &&
		!s.terminalResponses.contains(parent) && parent != s.activeResponseID
}

// Caller holds connMu. A control needs a receipt for the exact response:
// the raw read loop can observe response.created before dispatch has attributed
// that event to its prepared business frame.
func (s *codexWebsocketSession) receivedRootLocked(id string) (helps.CodexSessionRoot, bool) {
	for i := len(s.rootReceipts) - 1; i >= 0; i-- {
		if receipt := s.rootReceipts[i]; receipt.id == id {
			return receipt.root, true
		}
	}
	return helps.CodexSessionRoot{}, false
}

var errCodexInterruptAlreadyTerminal = errors.New("websocket interrupt target already terminal")

// Lifecycle and response state must be read together; a completed response
// handles its own interrupt locally, even after its read channel is cleared.
func (s *codexWebsocketSession) interruptTarget(conn *websocket.Conn, targetID string, callerScope string) (codexWebsocketDeviceSnapshot, error) {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.conn != conn {
		return codexWebsocketDeviceSnapshot{}, cliproxyexecutor.ErrNoActiveUpstreamWebsocket
	}
	if s.device.policy.SessionMode() && (s.device.callerScope == "" || callerScope != s.device.callerScope) {
		return s.device, cliproxyexecutor.ErrUpstreamWebsocketInterruptRejected
	}
	s.activeMu.Lock()
	defer s.activeMu.Unlock()
	if s.terminalConn == conn && s.terminalErr != nil {
		return s.device, s.terminalErr
	}
	if s.responseStateConn == conn && s.terminalResponses.contains(targetID) {
		return s.device, errCodexInterruptAlreadyTerminal
	}
	if s.responseStateConn == conn && s.terminalResponses.incomplete && targetID != s.activeResponseID {
		// An evicted old target cannot fall through to local cancellation of
		// a newer turn when this connection's active channel has been cleared.
		return s.device, cliproxyexecutor.ErrUpstreamWebsocketInterruptRejected
	}
	if s.activeConn != conn || s.activeCh == nil {
		return s.device, cliproxyexecutor.ErrNoActiveUpstreamWebsocket
	}
	// Converged public identities are shared across executions. A control
	// must address a response this execution observed on this socket.
	if s.device.policy.SessionMode() && s.activeResponseID == "" {
		return s.device, cliproxyexecutor.ErrUpstreamWebsocketInterruptRejected
	}
	if s.activeResponseTerminal || s.activeResponseID != "" && s.activeResponseID != targetID {
		return s.device, cliproxyexecutor.ErrUpstreamWebsocketInterruptRejected
	}
	// An interrupt has its own context. It still acts on behalf of the active
	// request, which may have a different live predicate from the socket.
	device := s.device
	if device.policy.SessionMode() {
		root, ok := s.receivedRootLocked(targetID)
		if !ok {
			return device, cliproxyexecutor.ErrUpstreamWebsocketInterruptRejected
		}
		if root != device.root {
			device.root = root
			device.sessionIDs = device.policy.SessionIDs(helps.CodexLogicalTurn{Root: root})
		}
	}
	device.registrationChecker = nil
	if s.activeRegistration.registrationChecker != nil || s.activeRegistration.fileDone != nil {
		device.codexWebsocketRegistration = s.activeRegistration
	}
	return device, nil
}

type codexWebsocketRead struct {
	conn    *websocket.Conn
	msgType int
	payload []byte
	outcome *codexWebsocketReadOutcome
}

// Successful off-mode events need no outcome. A protected queue shares four
// immutable observations; only a terminal transport error allocates its own.
// Keeping cold state out of each slot also makes the shared read queue smaller.
type codexWebsocketReadOutcome struct {
	err                                   error
	budget                                *codexWebsocketReadBudget
	previouslyTerminal, historyIncomplete bool
}

func websocketReadError(conn *websocket.Conn, err error) codexWebsocketRead {
	event := codexWebsocketRead{conn: conn}
	if err != nil {
		event.outcome = &codexWebsocketReadOutcome{err: err}
	}
	return event
}

func (e codexWebsocketRead) err() error {
	if e.outcome == nil {
		return nil
	}
	return e.outcome.err
}

func (e codexWebsocketRead) previouslyTerminal() bool {
	return e.outcome != nil && e.outcome.previouslyTerminal
}

func (e codexWebsocketRead) historyIncomplete() bool {
	return e.outcome != nil && e.outcome.historyIncomplete
}

func (s *codexWebsocketSession) setActive(conn *websocket.Conn, ch chan codexWebsocketRead) {
	if s == nil {
		return
	}
	s.activeMu.Lock()
	s.setActiveLocked(conn, ch, codexWebsocketRegistration{})
	s.activeMu.Unlock()
}

func (s *codexWebsocketSession) setActiveLocked(conn *websocket.Conn, ch chan codexWebsocketRead, registration codexWebsocketRegistration) {
	if s.activeCancel != nil {
		s.activeCancel()
		s.activeCancel = nil
		s.activeDone = nil
	}
	s.activeConn = conn
	s.activeCh = ch
	s.activeRegistration = registration
	s.activeReadBudget = nil
	s.activeResponseID = ""
	s.activeResponseTerminal = false
	if conn != nil && ch != nil {
		activeCtx, activeCancel := context.WithCancel(context.Background())
		s.activeDone = activeCtx.Done()
		s.activeCancel = activeCancel
	}
}

func (s *codexWebsocketSession) activate(conn *websocket.Conn) chan codexWebsocketRead {
	return s.activateWithRegistration(conn, codexWebsocketRegistration{})
}

func (s *codexWebsocketSession) activateWithRegistration(conn *websocket.Conn, registration codexWebsocketRegistration) chan codexWebsocketRead {
	if s == nil || conn == nil {
		return nil
	}
	ch := make(chan codexWebsocketRead, 4096)
	// The bound physical connection decides whether this attempt is protected.
	// Shared transports (including xAI) retain their existing queue behavior.
	s.connMu.Lock()
	protected := s.conn == conn && s.device.policy.Enabled
	s.connMu.Unlock()
	s.activeMu.Lock()
	defer s.activeMu.Unlock()
	if s.terminalConn == conn && s.terminalErr != nil {
		ch <- websocketReadError(conn, s.terminalErr)
		close(ch)
		return ch
	}
	s.setActiveLocked(conn, ch, registration)
	if protected {
		s.activeReadBudget = newCodexWebsocketReadBudget()
	}
	return ch
}

func (s *codexWebsocketSession) resetTerminalError(conn *websocket.Conn) {
	if s == nil || conn == nil {
		return
	}
	s.connMu.Lock()
	protected := s.conn == conn && s.device.policy.Enabled
	s.connMu.Unlock()
	s.activeMu.Lock()
	s.terminalConn = conn
	s.terminalErr = nil
	if s.responseStateConn != conn {
		s.responseStateConn = conn
		s.terminalResponses = codexTerminalHistory{bounded: protected}
	}
	s.activeMu.Unlock()
}

func (s *codexWebsocketSession) markTerminalError(conn *websocket.Conn, err error) bool {
	if s == nil || conn == nil || err == nil {
		return false
	}
	s.connMu.Lock()
	if s.conn != conn {
		s.connMu.Unlock()
		return false
	}
	s.activeMu.Lock()
	s.terminalConn = conn
	s.terminalErr = err
	s.activeMu.Unlock()
	s.connMu.Unlock()
	return true
}

func (s *codexWebsocketSession) activeForConn(conn *websocket.Conn) (chan codexWebsocketRead, <-chan struct{}) {
	if s == nil || conn == nil {
		return nil, nil
	}
	s.activeMu.Lock()
	defer s.activeMu.Unlock()
	if s.activeConn != conn {
		return nil, nil
	}
	return s.activeCh, s.activeDone
}

func clearRetryActiveState(sess *codexWebsocketSession, conn *websocket.Conn, ch chan codexWebsocketRead) bool {
	if sess == nil {
		return false
	}
	return sess.clearActive(conn, ch)
}

func (s *codexWebsocketSession) clearActive(conn *websocket.Conn, ch chan codexWebsocketRead) bool {
	if s == nil {
		return false
	}
	s.activeMu.Lock()
	defer s.activeMu.Unlock()
	if s.activeConn != conn || s.activeCh != ch {
		return false
	}
	s.activeConn = nil
	s.activeCh = nil
	s.activeRegistration = codexWebsocketRegistration{}
	s.activeReadBudget = nil
	s.activeResponseID = ""
	s.activeResponseTerminal = false
	if s.activeCancel != nil {
		s.activeCancel()
	}
	s.activeCancel = nil
	s.activeDone = nil
	return true
}

const codexWebsocketWriteChunkSize = 32 * 1024

var (
	testWebsocketWritePayloadHook func(conn *websocket.Conn)
	testWebsocketWriteChunkHook   func(chunkIndex int, totalChunks int)
)

func (s *codexWebsocketSession) writeMessage(conn *websocket.Conn, msgType int, payload []byte, beforeWrite ...func() error) error {
	if s == nil {
		return fmt.Errorf("codex websockets executor: session is nil")
	}
	if conn == nil {
		return fmt.Errorf("codex websockets executor: websocket conn is nil")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if testWebsocketWritePayloadHook != nil {
		testWebsocketWritePayloadHook(conn)
	}
	if len(beforeWrite) != 0 {
		if err := beforeWrite[0](); err != nil {
			return err
		}
	}
	if len(payload) <= codexWebsocketWriteChunkSize {
		return conn.WriteMessage(msgType, payload)
	}
	w, errNext := conn.NextWriter(msgType)
	if errNext != nil {
		return errNext
	}
	totalChunks := (len(payload) + codexWebsocketWriteChunkSize - 1) / codexWebsocketWriteChunkSize
	for i := 0; i < len(payload); i += codexWebsocketWriteChunkSize {
		end := i + codexWebsocketWriteChunkSize
		if end > len(payload) {
			end = len(payload)
		}
		chunkIdx := i / codexWebsocketWriteChunkSize
		if testWebsocketWriteChunkHook != nil {
			testWebsocketWriteChunkHook(chunkIdx, totalChunks)
		}
		if _, errWrite := w.Write(payload[i:end]); errWrite != nil {
			_ = w.Close()
			return errWrite
		}
	}
	return w.Close()
}

func (s *codexWebsocketSession) setMultiAgentV2Optimized(conn *websocket.Conn, optimized bool) {
	if s == nil || conn == nil {
		return
	}
	s.connMu.Lock()
	if s.conn == conn {
		if optimized {
			s.multiAgentV2OptimizedConn = conn
		} else {
			s.multiAgentV2OptimizedConn = nil
		}
	}
	s.connMu.Unlock()
}

func (s *codexWebsocketSession) isMultiAgentV2Optimized(conn *websocket.Conn) bool {
	if s == nil || conn == nil {
		return false
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	return s.conn == conn && s.multiAgentV2OptimizedConn == conn
}

// sendTerminalWebsocketRead reports whether it invalidated a full channel's connection before waiting.
func sendTerminalWebsocketRead(ch chan<- codexWebsocketRead, done <-chan struct{}, event codexWebsocketRead, invalidate func()) bool {
	select {
	case ch <- event:
		return false
	case <-done:
		return false
	default:
	}

	invalidated := invalidate != nil
	if invalidated {
		invalidate()
	}
	select {
	case ch <- event:
	case <-done:
	}
	return invalidated
}

func (s *codexWebsocketSession) configureConn(conn *websocket.Conn) {
	if s == nil || conn == nil {
		return
	}
	s.resetTerminalError(conn)
	s.resetUpstreamDisconnectError(conn)
	conn.SetPingHandler(func(appData string) error {
		sessionID := ""
		if s != nil {
			sessionID = s.sessionID
		}
		sessionKind := sessionObjectKind(s)
		log.Debugf("codex websockets: upstream ping received session=%s session_object=%s ping_bytes=%d", sessionID, sessionKind, len(appData))
		log.Debugf("codex websockets: upstream pong write started session=%s session_object=%s", sessionID, sessionKind)
		start := time.Now()
		// Gorilla websocket allows concurrent WriteControl with WriteMessage.
		// Avoid writeMu here so keepalive pongs are not starved by long payload writes.
		errPong := conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(10*time.Second))
		if errPong != nil {
			log.Warnf("codex websockets: upstream pong write failed session=%s session_object=%s duration=%v err=%v", sessionID, sessionKind, time.Since(start), errPong)
		} else {
			log.Debugf("codex websockets: upstream pong replied session=%s session_object=%s duration=%v", sessionID, sessionKind, time.Since(start))
		}
		return errPong
	})
	defaultCloseHandler := conn.CloseHandler()
	conn.SetCloseHandler(func(code int, text string) error {
		s.setUpstreamDisconnectError(conn, &websocket.CloseError{Code: code, Text: text})
		return defaultCloseHandler(code, text)
	})
}

func (s *codexWebsocketSession) bindExecutionLifecycle(opts cliproxyexecutor.Options, conn *websocket.Conn, closer *websocketConnectionCloser, model string) error {
	if closer == nil {
		return fmt.Errorf("codex websockets executor: websocket connection closer is nil")
	}
	if s == nil {
		return cliproxyexecutor.BindExecutionResource(opts, closer)
	}
	lifecycle := opts.ExecutionLifecycle
	if lifecycle == nil || conn == nil {
		return nil
	}

	s.lifecycleBindMu.Lock()
	defer s.lifecycleBindMu.Unlock()

	s.connMu.Lock()
	if s.conn == conn && s.connCloser == nil {
		s.connCloser = closer
	}
	alreadyBound := s.conn == conn && s.connCloser == closer && s.lifecycle == lifecycle
	s.connMu.Unlock()
	if alreadyBound {
		return nil
	}

	if errBind := lifecycle.Bind(func() error {
		return s.closeBoundConnection(conn, closer, lifecycle)
	}); errBind != nil {
		return errBind
	}
	if retained, ok := lifecycle.(interface{ Retain() }); ok {
		retained.Retain()
	}

	s.connMu.Lock()
	if s.conn != conn || s.connCloser != closer {
		s.connMu.Unlock()
		return fmt.Errorf("codex websockets executor: websocket connection closed during lifecycle bind")
	}
	previous := s.lifecycle
	s.lifecycle = lifecycle
	s.lifecycleModel = strings.TrimSpace(model)
	s.connMu.Unlock()
	if previous != nil && previous != lifecycle {
		previous.End("target_replaced")
	}
	return nil
}

func (s *codexWebsocketSession) closeBoundConnection(conn *websocket.Conn, closer *websocketConnectionCloser, lifecycle cliproxyexecutor.ExecutionLifecycle) error {
	if s == nil || conn == nil {
		return nil
	}
	s.detachConnection(conn, lifecycle)
	errClose := closer.Close()
	go lifecycle.End("connection_closed")
	return errClose
}

func (s *codexWebsocketSession) detachConnection(conn *websocket.Conn, lifecycle cliproxyexecutor.ExecutionLifecycle) *websocketConnectionCloser {
	if s == nil || conn == nil {
		return nil
	}
	s.connMu.Lock()
	var closer *websocketConnectionCloser
	matched := s.conn == conn
	if matched {
		closer = s.connCloser
		s.conn = nil
		s.device = codexWebsocketDeviceSnapshot{}
		s.connCloser = nil
		s.connCfg = nil
		s.hasConnCfg = false
		s.multiAgentV2OptimizedConn = nil
		if s.readerConn == conn {
			s.readerConn = nil
		}
	}
	if (lifecycle == nil && matched) || (lifecycle != nil && s.lifecycle == lifecycle) {
		s.lifecycle = nil
		s.lifecycleModel = ""
	}
	s.connMu.Unlock()
	return closer
}

func closeWebsocketAfterBindFailure(sess *codexWebsocketSession, conn *websocket.Conn, closer *websocketConnectionCloser) {
	if conn == nil || closer == nil {
		return
	}
	if sess != nil {
		sess.detachConnection(conn, nil)
	}
	if errClose := closer.Close(); errClose != nil {
		log.Errorf("websockets executor: close lifecycle bind failure connection error: %v", errClose)
	}
}

func websocketSessionTargetChanged(sess *codexWebsocketSession, authID string, wsURL string, proxyURL string, useSIWC ...bool) bool {
	if sess == nil {
		return false
	}

	sess.connMu.Lock()
	defer sess.connMu.Unlock()
	if strings.TrimSpace(sess.authID) == "" && strings.TrimSpace(sess.wsURL) == "" {
		return false
	}
	return !websocketSessionTargetMatches(sess, authID, wsURL, proxyURL, useSIWC...)
}

func existingWebsocketSessionConn(sess *codexWebsocketSession, authID string, wsURL string, proxyURL string, useSIWC ...bool) (*websocket.Conn, *websocketConnectionCloser) {
	if sess == nil {
		return nil, nil
	}
	sess.connMu.Lock()
	conn := sess.conn
	closer := sess.connCloser
	matches := conn != nil && closer != nil && websocketSessionTargetMatches(sess, authID, wsURL, proxyURL, useSIWC...)
	sess.connMu.Unlock()
	if !matches || sess.upstreamDisconnectError(conn) != nil {
		return nil, nil
	}
	return conn, closer
}

// This variant is used only by Codex; other providers sharing the session
// transport keep the original target-only contract.
func existingCodexWebsocketSessionConn(sess *codexWebsocketSession, authID, wsURL, proxyURL string, useSIWC bool, device codexWebsocketDeviceSnapshot) (*websocket.Conn, *websocketConnectionCloser) {
	if sess == nil {
		return nil, nil
	}
	// Keep the baseline single transport snapshot. A second pointer check could
	// turn an off-mode transport loss into a newly introduced replay rejection.
	sess.connMu.Lock()
	conn := sess.conn
	closer := sess.connCloser
	// A 101 without a business frame has no conversation to continue. Full
	// requests can still claim this connection through ensureUpstreamConnWithSIWC.
	matches := conn != nil && closer != nil && !sess.device.awaitingFirstFrame && (!sess.deviceRetired || !device.policy.Enabled && !sess.lastHandshakeDeviceEnabled) && websocketSessionTargetMatches(sess, authID, wsURL, proxyURL, useSIWC) && sess.acceptsDeviceHandshake(device)
	sess.connMu.Unlock()
	if !matches || sess.upstreamDisconnectError(conn) != nil {
		return nil, nil
	}
	return conn, closer
}

func (s *codexWebsocketSession) effectiveConfig(authID string, fallback *config.Config) *config.Config {
	if s == nil {
		return fallback
	}
	s.connMu.Lock()
	sameConn := s.conn != nil && s.hasConnCfg && strings.TrimSpace(s.authID) == strings.TrimSpace(authID)
	cfg := s.connCfg
	s.connMu.Unlock()
	if sameConn {
		return cfg
	}
	return fallback
}

func websocketSessionTargetMatches(sess *codexWebsocketSession, authID string, wsURL string, proxyURL string, useSIWC ...bool) bool {
	if len(useSIWC) > 0 && sess.useSIWC != useSIWC[0] {
		return false
	}
	return strings.TrimSpace(sess.authID) == strings.TrimSpace(authID) &&
		strings.TrimSpace(sess.wsURL) == strings.TrimSpace(wsURL) &&
		strings.TrimSpace(sess.proxyURL) == strings.TrimSpace(proxyURL)
}

func codexWebsocketRequestUsesSIWC(ctx context.Context, auth *cliproxyauth.Auth, headers http.Header, explicitUseSIWC ...bool) bool {
	if len(explicitUseSIWC) > 0 {
		return explicitUseSIWC[0]
	}
	if !codexUseSIWC(auth) {
		return false
	}
	if headers != nil {
		if authHeader := strings.TrimSpace(headers.Get("Authorization")); strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
			tok := strings.TrimSpace(authHeader[len("Bearer "):])
			if siwcTok := codexSIWCAccessToken(auth); siwcTok != "" && tok != "" {
				return tok == siwcTok
			}
		}
	}
	return codexUseSIWCForRequest(ctx, auth, headers)
}

func detachMismatchedWebsocketSessionConn(sess *codexWebsocketSession, authID string, wsURL string, proxyURL string, useSIWC ...bool) (*websocket.Conn, *websocketConnectionCloser, string, string, cliproxyexecutor.ExecutionLifecycle) {
	return detachMismatchedCodexWebsocketSessionConn(sess, authID, wsURL, proxyURL, nil, useSIWC...)
}

func detachMismatchedCodexWebsocketSessionConn(sess *codexWebsocketSession, authID, wsURL, proxyURL string, device *codexWebsocketDeviceSnapshot, useSIWC ...bool) (*websocket.Conn, *websocketConnectionCloser, string, string, cliproxyexecutor.ExecutionLifecycle) {
	if sess == nil {
		return nil, nil, "", "", nil
	}

	sess.connMu.Lock()
	defer sess.connMu.Unlock()
	conn := sess.conn
	if conn == nil || (websocketSessionTargetMatches(sess, authID, wsURL, proxyURL, useSIWC...) && (device == nil || sess.acceptsDeviceHandshake(*device))) {
		return nil, nil, "", "", nil
	}

	previousAuthID := sess.authID
	previousWSURL := sess.wsURL
	lifecycle := sess.lifecycle
	closer := sess.connCloser
	sess.lifecycle = nil
	sess.lifecycleModel = ""
	sess.conn = nil
	sess.device = codexWebsocketDeviceSnapshot{}
	sess.connCloser = nil
	sess.connCfg = nil
	sess.hasConnCfg = false
	sess.useSIWC = false
	sess.multiAgentV2OptimizedConn = nil
	if sess.readerConn == conn {
		sess.readerConn = nil
	}
	return conn, closer, previousAuthID, previousWSURL, lifecycle
}

func configureRawCodexWebsocketConn(conn *websocket.Conn, authID string, wsURL string) {
	if conn == nil {
		return
	}
	conn.SetPingHandler(func(appData string) error {
		log.Debugf("codex websockets: upstream ping received session= session_object=none ping_bytes=%d", len(appData))
		log.Debugf("codex websockets: upstream pong write started session= session_object=none")
		start := time.Now()
		errPong := conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(10*time.Second))
		if errPong != nil {
			log.Warnf("codex websockets: upstream pong write failed session= session_object=none duration=%v err=%v", time.Since(start), errPong)
		} else {
			log.Debugf("codex websockets: upstream pong replied session= session_object=none duration=%v", time.Since(start))
		}
		return errPong
	})
}

func (s *codexWebsocketSession) setLastEventType(conn *websocket.Conn, eventType string) {
	if s == nil || conn == nil || eventType == "" {
		return
	}
	s.lastEventMu.Lock()
	if s.lastEventConn == conn {
		s.lastEventType = eventType
	}
	s.lastEventMu.Unlock()
}

func (s *codexWebsocketSession) getLastEventType(conn *websocket.Conn) string {
	if s == nil || conn == nil {
		return ""
	}
	s.lastEventMu.Lock()
	defer s.lastEventMu.Unlock()
	if s.lastEventConn != conn {
		return ""
	}
	return s.lastEventType
}

func newEphemeralCodexWebsocketSession() *codexWebsocketSession {
	return &codexWebsocketSession{
		sessionID:            "",
		upstreamDisconnectCh: make(chan error, 1),
	}
}

// A request without a downstream session ID still owns a physical, authenticated
// socket. Keep it visible to credential removal only while this request is live.
func (e *CodexWebsocketsExecutor) trackEphemeralDevice(ctx context.Context, sess *codexWebsocketSession, owner codexWebsocketAuthOwner) (func(), error) {
	store := e.sessionStore()
	store.mu.Lock()
	if store.ephemeralDevices == nil {
		store.ephemeralDevices = make(map[*codexWebsocketSession]codexWebsocketAuthOwner)
	}
	store.ephemeralDevices[sess] = owner
	store.mu.Unlock()
	release := func() {
		store.mu.Lock()
		delete(store.ephemeralDevices, sess)
		if len(store.ephemeralDevices) == 0 {
			store.ephemeralDevices = nil
		}
		store.mu.Unlock()
	}
	// An owner may have been removed during preparation, before registration.
	// Read the caller's live check after publishing this request, outside locks.
	if !cliproxyexecutor.WebsocketAuthEnabled(ctx, owner.authID) {
		release()
		return nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
	}
	return release, nil
}

func (s *codexWebsocketSession) resetUpstreamDisconnectError(conn *websocket.Conn) {
	if s == nil || conn == nil {
		return
	}
	s.upstreamDisconnectErrMu.Lock()
	s.upstreamDisconnectErrConn = conn
	s.upstreamDisconnectErr = nil
	s.upstreamDisconnectErrMu.Unlock()

	s.lastEventMu.Lock()
	s.lastEventConn = conn
	s.lastEventType = ""
	s.lastEventMu.Unlock()
}

func (s *codexWebsocketSession) setUpstreamDisconnectError(conn *websocket.Conn, err error) {
	if s == nil || conn == nil || err == nil {
		return
	}
	s.upstreamDisconnectErrMu.Lock()
	if s.upstreamDisconnectErrConn == conn && s.upstreamDisconnectErr == nil {
		s.upstreamDisconnectErr = err
	}
	s.upstreamDisconnectErrMu.Unlock()
}

func (s *codexWebsocketSession) upstreamDisconnectError(conn *websocket.Conn) error {
	if s == nil || conn == nil {
		return nil
	}
	s.upstreamDisconnectErrMu.RLock()
	defer s.upstreamDisconnectErrMu.RUnlock()
	if s.upstreamDisconnectErrConn != conn {
		return nil
	}
	return s.upstreamDisconnectErr
}

func (s *codexWebsocketSession) notifyUpstreamDisconnect(err error) {
	if s == nil {
		return
	}
	if cliproxyexecutor.IsUpstreamWebsocketTurnError(err) {
		// The active turn reports it; an idle loss ends no turn and keeps the downstream socket.
		return
	}
	s.upstreamDisconnectOnce.Do(func() {
		if s.upstreamDisconnectCh == nil {
			return
		}
		select {
		case s.upstreamDisconnectCh <- err:
		default:
		}
		close(s.upstreamDisconnectCh)
	})
}

func executionSessionIDFromOptions(opts cliproxyexecutor.Options) string {
	if len(opts.Metadata) == 0 {
		return ""
	}
	raw, ok := opts.Metadata[cliproxyexecutor.ExecutionSessionMetadataKey]
	if !ok || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case []byte:
		return strings.TrimSpace(string(v))
	default:
		return ""
	}
}

func (e *CodexWebsocketsExecutor) getOrCreateSession(sessionID string) *codexWebsocketSession {
	return e.namedSession(sessionID, false)
}

func (e *CodexWebsocketsExecutor) namedSession(sessionID string, forCompaction bool) *codexWebsocketSession {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || e == nil {
		return nil
	}
	store := e.sessionStore()
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.sessions == nil {
		store.sessions = make(map[string]*codexWebsocketSession)
	}
	if sess, ok := store.sessions[sessionID]; ok && sess != nil {
		if !forCompaction {
			sess.compactionRefs = 0
		} else if sess.compactionRefs != 0 {
			sess.compactionRefs++
		}
		return sess
	}
	sess := &codexWebsocketSession{
		sessionID:            sessionID,
		upstreamDisconnectCh: make(chan error, 1),
	}
	if forCompaction {
		sess.compactionRefs = 1
	}
	store.sessions[sessionID] = sess
	return sess
}

func (e *CodexWebsocketsExecutor) releaseCompactionSession(sess *codexWebsocketSession) {
	sess.reqMu.Unlock()
	store := e.sessionStore()
	store.mu.Lock()
	defer store.mu.Unlock()
	if sess.compactionRefs > 0 {
		sess.compactionRefs--
		if sess.compactionRefs == 0 && store.sessions[sess.sessionID] == sess {
			delete(store.sessions, sess.sessionID)
		}
	}
}

func (e *CodexWebsocketsExecutor) UpstreamDisconnectChan(sessionID string) <-chan error {
	sess := e.getOrCreateSession(sessionID)
	if sess == nil {
		return nil
	}
	return sess.upstreamDisconnectCh
}

func (e *CodexWebsocketsExecutor) ensureUpstreamConn(ctx context.Context, auth *cliproxyauth.Auth, sess *codexWebsocketSession, authID string, wsURL string, headers http.Header) (*websocket.Conn, *websocketConnectionCloser, *http.Response, error) {
	return e.ensureUpstreamConnWithSIWC(ctx, auth, sess, authID, wsURL, headers, codexWebsocketRequestUsesSIWC(ctx, auth, headers))
}

func (e *CodexWebsocketsExecutor) ensureUpstreamConnWithSIWC(ctx context.Context, auth *cliproxyauth.Auth, sess *codexWebsocketSession, authID string, wsURL string, headers http.Header, useSIWC bool, devices ...codexWebsocketDeviceSnapshot) (*websocket.Conn, *websocketConnectionCloser, *http.Response, error) {
	var device codexWebsocketDeviceSnapshot
	if len(devices) > 0 {
		device = devices[0]
	}
	// An old selected attempt must not detach a newer registration's socket.
	if !device.registrationCurrent() {
		return nil, nil, nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
	}
	if sess == nil {
		conn, closer, resp, err := e.dialCodexWebsocket(ctx, auth, wsURL, headers, device.policy.Enabled)
		if conn != nil {
			configureRawCodexWebsocketConn(conn, authID, wsURL)
		}
		return conn, closer, resp, err
	}
	proxyURL := executionProxyURL(ctx, sess.effectiveConfig(authID, e.cfg), auth)
	if staleConn, staleCloser, staleAuthID, staleWSURL, staleLifecycle := detachMismatchedCodexWebsocketSessionConn(sess, authID, wsURL, proxyURL, &device, useSIWC); staleConn != nil {
		staleLastEvent := sess.getLastEventType(staleConn)
		logCodexWebsocketDisconnectedWithLastEvent(sess, sess.sessionID, staleAuthID, staleWSURL, "target_changed", staleLastEvent, nil)
		if staleCloser != nil {
			if errClose := staleCloser.Close(); errClose != nil {
				log.Errorf("codex websockets executor: close stale websocket error: %v", errClose)
			}
		}
		if staleLifecycle != nil {
			staleLifecycle.End("target_changed")
		}
	}

	sess.connMu.Lock()
	conn := sess.conn
	closer := sess.connCloser
	readerConn := sess.readerConn
	protectDial := device.policy.Enabled || sess.lastHandshakeDeviceEnabled
	matches := (!protectDial || !sess.deviceRetired) && (conn == nil || websocketSessionTargetMatches(sess, authID, wsURL, proxyURL, useSIWC) && sess.acceptsDeviceHandshake(device))
	sess.connMu.Unlock()
	if !matches {
		return nil, nil, nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
	}
	if conn != nil {
		if readerConn != conn {
			sess.connMu.Lock()
			sess.readerConn = conn
			sess.connMu.Unlock()
			sess.configureConn(conn)
			go e.readUpstreamLoop(sess, conn)
		}
		logCodexWebsocketConnectedWithReused(sess, sess.sessionID, authID, wsURL, true)
		return conn, closer, nil, nil
	}
	if errLoss := cliproxyexecutor.WebsocketInputLossError(ctx); errLoss != nil {
		return nil, nil, nil, errLoss
	}

	dialProxyURL := executionProxyURL(ctx, e.cfg, auth)
	owner := codexWebsocketAuthOwner{authID: authID, manager: weak.Make(device.manager())}
	if auth != nil {
		owner.epoch = auth.RegistrationEpoch
	}
	if protectDial {
		dialCtx, finish, err := sess.startDeviceDial(ctx, owner)
		if err != nil {
			return nil, nil, nil, err
		}
		defer finish()
		ctx = dialCtx
		// Credential removal either sees this pending dial or has already
		// changed the live registration. No Manager lock spans network I/O.
		if !device.registrationCurrent() {
			return nil, nil, nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
		}
	}
	conn, closer, resp, errDial := e.dialCodexWebsocket(ctx, auth, wsURL, headers, protectDial)
	sess.connMu.Lock()
	if protectDial && (sess.deviceRetired || device.fileRetired() || ctx.Err() != nil) {
		err := context.Cause(ctx)
		if err == nil {
			err = cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
		}
		sess.connMu.Unlock()
		_ = closer.Close()
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		// A cancelled upgrade response cannot authorize a fallback HTTP send.
		return nil, nil, nil, err
	}
	if errDial != nil {
		sess.connMu.Unlock()
		return nil, closer, resp, errDial
	}
	if sess.conn != nil {
		if !websocketSessionTargetMatches(sess, authID, wsURL, dialProxyURL, useSIWC) || !sess.acceptsDeviceHandshake(device) {
			sess.connMu.Unlock()
			if errClose := closer.Close(); errClose != nil {
				log.Errorf("codex websockets executor: close competing websocket error: %v", errClose)
			}
			return nil, nil, nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
		}
		previous := sess.conn
		previousCloser := sess.connCloser
		sess.connMu.Unlock()
		if errClose := closer.Close(); errClose != nil {
			log.Errorf("codex websockets executor: close websocket error: %v", errClose)
		}
		logCodexWebsocketConnectedWithReused(sess, sess.sessionID, authID, wsURL, true)
		return previous, previousCloser, nil, nil
	}
	sess.conn = conn
	device.awaitingFirstFrame = device.policy.Enabled
	device.identity = device.policy.HandshakeHeaders(headers, device.identity)
	sess.device = device
	sess.lastHandshakeDeviceEnabled = device.policy.Enabled
	sess.lastHandshakeEpoch = owner.epoch
	sess.lastHandshakeManager = owner.manager
	sess.connCloser = closer
	sess.connCfg = e.cfg
	sess.hasConnCfg = true
	sess.multiAgentV2OptimizedConn = nil
	sess.wsURL = wsURL
	sess.authID = authID
	sess.proxyURL = dialProxyURL
	sess.useSIWC = useSIWC
	sess.readerConn = conn
	sess.connMu.Unlock()

	sess.configureConn(conn)
	go e.readUpstreamLoop(sess, conn)
	logCodexWebsocketConnectedWithReused(sess, sess.sessionID, authID, wsURL, false)
	return conn, closer, resp, nil
}

func (e *CodexWebsocketsExecutor) readUpstreamLoop(sess *codexWebsocketSession, conn *websocket.Conn) {
	if e == nil || sess == nil || conn == nil {
		return
	}
	// configureConn initializes this before starting the reader. The history
	// policy changes only when responseStateConn changes to a new physical
	// connection; a mode change cannot rebind this reader's connection.
	sess.activeMu.Lock()
	protected := sess.responseStateConn == conn && sess.terminalResponses.bounded
	sess.activeMu.Unlock()
	for {
		_ = conn.SetReadDeadline(time.Now().Add(codexResponsesWebsocketIdleTimeout))
		msgType, payload, errRead := conn.ReadMessage()
		if errRead != nil {
			sess.connMu.Lock()
			recoverTransport := sess.recoverTransport
			sess.connMu.Unlock()
			if recoverTransport {
				errRead = codexWebsocketTurnTransportError(errRead)
			}
			sess.markTerminalError(conn, errRead)
			invalidate := func() {
				e.invalidateUpstreamConn(sess, conn, "upstream_disconnected", errRead)
			}
			invalidated := false
			if cliproxyexecutor.IsUpstreamWebsocketTurnError(errRead) {
				// Drop the dead connection before the turn error is visible, so the next
				// create reconnects instead of writing to it.
				invalidate()
				invalidated = true
			}
			ch, done := sess.activeForConn(conn)
			if ch != nil {
				invalidated = sendTerminalWebsocketRead(ch, done, websocketReadError(conn, errRead), invalidate)
				if sess.clearActive(conn, ch) {
					close(ch)
				}
			}
			if !invalidated {
				invalidate()
			}
			return
		}

		if msgType != websocket.TextMessage {
			if msgType == websocket.BinaryMessage {
				errBinary := fmt.Errorf("codex websockets executor: unexpected binary message")
				sess.markTerminalError(conn, errBinary)
				invalidate := func() {
					e.invalidateUpstreamConn(sess, conn, "unexpected_binary", errBinary)
				}
				invalidated := false
				ch, done := sess.activeForConn(conn)
				if ch != nil {
					invalidated = sendTerminalWebsocketRead(ch, done, websocketReadError(conn, errBinary), invalidate)
					if sess.clearActive(conn, ch) {
						close(ch)
					}
				}
				if !invalidated {
					invalidate()
				}
				return
			}
			continue
		}

		previouslyTerminal, historyIncomplete := false, false
		wirePayload := payload
		payload = bytes.TrimSpace(payload)
		var eventType, responseID, observationID string
		var failure bool
		if len(payload) > 0 {
			eventType = strings.Clone(ojson.GetBytesNoCopy(payload, "type").String())
			if eventType != "" {
				sess.setLastEventType(conn, eventType)
			}
			// Track the running response before delivery: downstream may
			// still be processing this turn after its active read channel is
			// cleared, and interrupts arriving after the completion must not
			// forward while teardown is still pending. Terminal events only
			// end their own response; a duplex socket can reject a queued
			// create while another response is still running.
			//
			// Failure events (error, response.failed) use the duplex
			// attribution shapes: an explicit response id (response.id or
			// top-level response_id) ends only that response, while an
			// id-less failure ends the running one. Success terminals only
			// carry response.id, and one without an id is left unattributed,
			// as before.
			responseID = strings.Clone(ojson.GetBytesNoCopy(payload, "response.id").String())
			failure = eventType == "error" || eventType == "response.failed"
			if failure && responseID == "" {
				responseID = strings.Clone(ojson.GetBytesNoCopy(payload, "response_id").String())
			}
			// Nonterminal events can identify their owner with response_id,
			// but that observation must not broaden the control-state ID
			// contract above. Off does not need this additional lookup.
			observationID = responseID
			if protected && observationID == "" {
				observationID = ojson.GetBytesNoCopy(payload, "response_id").String()
			}
		}

		// Observe history, update control state, and select the recipient in
		// one critical section. Off deltas retain their single delivery lock.
		sess.activeMu.Lock()
		if sess.responseStateConn == conn {
			if protected {
				previouslyTerminal = observationID != "" && sess.terminalResponses.contains(observationID)
				historyIncomplete = sess.terminalResponses.incomplete
			}
			if eventType == "response.created" {
				if responseID != "" && sess.activeConn == conn && sess.activeCh != nil && !previouslyTerminal {
					sess.activeResponseID = responseID
					sess.activeResponseTerminal = false
				}
			} else if isTerminalEvent(eventType) {
				terminalID := responseID
				if terminalID == "" && failure && !historyIncomplete {
					// Before any history is lost, preserve the existing id-less
					// failure contract. Afterwards attribution belongs to duplex.
					terminalID = sess.activeResponseID
				}
				historyID := terminalID
				if protected && observationID != "" && observationID != historyID {
					// A terminal alias still proves a prior response for the
					// observer without changing the active control ID contract.
					historyID = strings.Clone(observationID)
				}
				if historyID != "" && eventType != "error" {
					// Match the pre-existing terminal-ID recording,
					// which never covered error events.
					sess.terminalResponses.remember(historyID)
				}
				if terminalID != "" && sess.activeResponseID == terminalID {
					sess.activeResponseTerminal = true
				}
			}
		}
		ch, done, budget := sess.activeCh, sess.activeDone, sess.activeReadBudget
		if sess.activeConn != conn {
			ch = nil
		}
		sess.activeMu.Unlock()
		if ch == nil {
			continue
		}
		if !budget.acquire(cap(wirePayload), done) {
			continue
		}
		select {
		case ch <- codexWebsocketRead{conn: conn, msgType: msgType, payload: wirePayload, outcome: budget.observation(previouslyTerminal, historyIncomplete)}:
		case <-done:
			budget.release(cap(wirePayload))
		}
	}
}

func (e *CodexWebsocketsExecutor) invalidateUpstreamConn(sess *codexWebsocketSession, conn *websocket.Conn, reason string, err error) {
	e.invalidateUpstreamConnWithNotify(sess, conn, reason, err, true)
}

func (e *CodexWebsocketsExecutor) invalidateUpstreamConnWithoutDisconnectNotify(sess *codexWebsocketSession, conn *websocket.Conn, reason string, err error) {
	e.invalidateUpstreamConnWithNotify(sess, conn, reason, err, false)
}

func (e *CodexWebsocketsExecutor) invalidateUpstreamConnWithNotify(sess *codexWebsocketSession, conn *websocket.Conn, reason string, err error, notify bool) {
	if sess == nil || conn == nil {
		return
	}

	sess.connMu.Lock()
	current := sess.conn
	authID := sess.authID
	wsURL := sess.wsURL
	sessionID := sess.sessionID
	if current == nil || current != conn {
		sess.connMu.Unlock()
		return
	}
	lifecycle := sess.lifecycle
	turnContext := sess.turnContext
	sess.turnContext = nil
	closer := sess.connCloser
	sess.lifecycle = nil
	sess.lifecycleModel = ""
	sess.conn = nil
	sess.device = codexWebsocketDeviceSnapshot{}
	sess.connCloser = nil
	sess.connCfg = nil
	sess.hasConnCfg = false
	sess.multiAgentV2OptimizedConn = nil
	if sess.readerConn == conn {
		sess.readerConn = nil
	}
	if cliproxyexecutor.IsUpstreamWebsocketTurnError(err) {
		cliproxyexecutor.NotifyWebsocketInputLoss(turnContext)
	}
	sess.connMu.Unlock()

	lastEvent := sess.getLastEventType(conn)
	logCodexWebsocketDisconnectedWithLastEvent(sess, sessionID, authID, wsURL, reason, lastEvent, err)
	if notify {
		sess.notifyUpstreamDisconnect(err)
	}
	if closer != nil {
		if errClose := closer.Close(); errClose != nil {
			log.Errorf("codex websockets executor: close websocket error: %v", errClose)
		}
	}
	if lifecycle != nil {
		preserveAttempt := cliproxyexecutor.IsUpstreamWebsocketTurnError(err) ||
			(!notify && err != nil && cliproxyexecutor.DownstreamWebsocket(turnContext))
		if owner, ok := lifecycle.(interface{ EndWebsocketTurn(context.Context, string) }); ok && preserveAttempt {
			// The turn's attempt must survive to deliver and account for its error.
			// Ending a retained lifecycle would otherwise cancel the buffered stream
			// before the Manager receives an upstream credential failure.
			owner.EndWebsocketTurn(turnContext, reason)
		} else {
			lifecycle.End(reason)
		}
	}
}

func (e *CodexWebsocketsExecutor) sessionStore() *codexWebsocketSessionStore {
	if e == nil {
		return nil
	}
	if e.store != nil {
		return e.store
	}
	return globalCodexWebsocketSessionStore
}

func (e *CodexWebsocketsExecutor) SharesExecutionSessionsWith(other cliproxyauth.ProviderExecutor) bool {
	if e == nil || other == nil {
		return false
	}
	store := e.sessionStore()
	if store == nil {
		return false
	}
	switch next := other.(type) {
	case *CodexWebsocketsExecutor:
		return next != nil && store == next.sessionStore()
	case *CodexAutoExecutor:
		return next != nil && next.wsExec != nil && store == next.wsExec.sessionStore()
	default:
		return false
	}
}

func (e *CodexWebsocketsExecutor) CloseAuthExecutionSessions(authID string) {
	e.CloseAuthExecutionSessionsThroughEpoch(authID, 0)
}

func (e *CodexWebsocketsExecutor) CloseAuthExecutionSessionsThroughEpoch(authID string, registrationEpoch uint64) {
	e.CloseAuthExecutionSessionsForManager(authID, registrationEpoch, nil)
}

func (e *CodexWebsocketsExecutor) CloseAuthExecutionSessionsForManager(authID string, registrationEpoch uint64, manager *cliproxyauth.Manager) {
	if e != nil {
		closeCodexWebsocketSessionsInStoreForAuthID(e.sessionStore(), codexWebsocketAuthOwner{authID: authID, epoch: registrationEpoch, manager: weak.Make(manager)}, "auth_removed")
	}
}

func (e *CodexWebsocketsExecutor) CloseExecutionSession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if e == nil {
		return
	}
	if sessionID == "" {
		return
	}
	if sessionID == cliproxyauth.CloseAllExecutionSessionsID {
		e.closeAllExecutionSessions("executor_shutdown")
		return
	}

	store := e.sessionStore()
	store.mu.Lock()
	sess := store.sessions[sessionID]
	delete(store.sessions, sessionID)
	store.mu.Unlock()

	e.closeExecutionSession(sess, "session_closed")
}

func (e *CodexWebsocketsExecutor) closeAllExecutionSessions(reason string) {
	if e == nil {
		return
	}

	store := e.store
	if store == nil {
		store = globalCodexWebsocketSessionStore
	}
	store.mu.Lock()
	sessions := make([]*codexWebsocketSession, 0, len(store.sessions))
	for sessionID, sess := range store.sessions {
		delete(store.sessions, sessionID)
		if sess != nil {
			sessions = append(sessions, sess)
		}
	}
	for sess := range store.ephemeralDevices {
		sessions = append(sessions, sess)
	}
	store.ephemeralDevices = nil
	store.mu.Unlock()

	for i := range sessions {
		e.closeExecutionSession(sessions[i], reason)
	}
}

func (e *CodexWebsocketsExecutor) closeExecutionSession(sess *codexWebsocketSession, reason string) {
	closeCodexWebsocketSession(sess, reason)
}

func closeCodexWebsocketSession(sess *codexWebsocketSession, reason string) {
	if sess == nil {
		return
	}
	_, detached := sess.detachForRemoval(nil)
	detached.close(sess, reason)
}

type detachedCodexWebsocket struct {
	conn          *websocket.Conn
	closer        *websocketConnectionCloser
	authID, wsURL string
	lifecycle     cliproxyexecutor.ExecutionLifecycle
}

// Select and detach the exact socket under the same lock used to install a
// completed dial. A still-pending newer registration keeps the session.
func (s *codexWebsocketSession) detachForRemoval(removed *codexWebsocketAuthOwner) (bool, detachedCodexWebsocket) {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	ownsPending := true
	for dial := range s.pendingDeviceDials {
		if removed == nil || removed.includes(dial.owner) {
			dial.cancel(cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError())
		} else {
			ownsPending = false
		}
	}
	if removed != nil {
		filter := *removed
		bound := codexWebsocketAuthOwner{authID: s.authID, epoch: s.lastHandshakeEpoch, manager: s.lastHandshakeManager}
		if !s.lastHandshakeDeviceEnabled {
			filter.authID, bound.authID = strings.TrimSpace(filter.authID), strings.TrimSpace(bound.authID)
		}
		matches := filter.includes(bound)
		if s.conn == nil && len(s.pendingDeviceDials) != 0 {
			matches = ownsPending
		}
		if !matches {
			return false, detachedCodexWebsocket{}
		}
	}
	if ownsPending {
		s.deviceRetired = true
	}
	detached := detachedCodexWebsocket{s.conn, s.connCloser, s.authID, s.wsURL, s.lifecycle}
	s.lifecycle = nil
	s.lifecycleModel = ""
	s.conn = nil
	s.device = codexWebsocketDeviceSnapshot{}
	s.connCloser = nil
	s.connCfg = nil
	s.hasConnCfg = false
	s.multiAgentV2OptimizedConn = nil
	if s.readerConn == detached.conn {
		s.readerConn = nil
	}
	return ownsPending, detached
}

func (d detachedCodexWebsocket) close(sess *codexWebsocketSession, reason string) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "session_closed"
	}
	if d.conn != nil {
		lastEvent := sess.getLastEventType(d.conn)
		logCodexWebsocketDisconnectedWithLastEvent(sess, sess.sessionID, d.authID, d.wsURL, reason, lastEvent, nil)
		if errClose := d.closer.Close(); errClose != nil {
			log.Errorf("codex websockets executor: close websocket error: %v", errClose)
		}
	}
	if d.lifecycle != nil {
		d.lifecycle.End(reason)
	}
}

func sessionObjectKind(sess *codexWebsocketSession) string {
	if sess == nil {
		return "none"
	}
	if strings.TrimSpace(sess.sessionID) != "" {
		return "persistent"
	}
	return "ephemeral"
}

func logCodexWebsocketConnected(sessionID string, authID string, wsURL string) {
	logCodexWebsocketConnectedWithReused(nil, sessionID, authID, wsURL, false)
}

func logCodexWebsocketConnectedWithReused(sess *codexWebsocketSession, sessionID string, authID string, wsURL string, reused bool) {
	sessionStr := strings.TrimSpace(sessionID)
	sessionKind := sessionObjectKind(sess)
	if reused {
		log.Infof("codex websockets: upstream connected session=%s auth=%s url=%s session_object=%s reused=true", sessionStr, strings.TrimSpace(authID), strings.TrimSpace(wsURL), sessionKind)
		return
	}
	log.Infof("codex websockets: upstream connected session=%s auth=%s url=%s session_object=%s reused=false", sessionStr, strings.TrimSpace(authID), strings.TrimSpace(wsURL), sessionKind)
}

func logCodexWebsocketDisconnected(sessionID string, authID string, wsURL string, reason string, err error) {
	logCodexWebsocketDisconnectedWithLastEvent(nil, sessionID, authID, wsURL, reason, "", err)
}

func isTerminalEvent(eventType string) bool {
	switch eventType {
	case "response.completed", "response.done", "response.incomplete", "response.failed", "error":
		return true
	default:
		return false
	}
}

func logCodexWebsocketDisconnectedWithLastEvent(sess *codexWebsocketSession, sessionID string, authID string, wsURL string, reason string, lastEvent string, err error) {
	sessionStr := strings.TrimSpace(sessionID)
	sessionKind := sessionObjectKind(sess)
	terminalStatus := isTerminalEvent(lastEvent)
	if err != nil {
		if lastEvent != "" {
			log.Infof("codex websockets: upstream disconnected session=%s auth=%s url=%s session_object=%s reason=%s last_event=%s is_terminal=%t err=%v", sessionStr, strings.TrimSpace(authID), strings.TrimSpace(wsURL), sessionKind, strings.TrimSpace(reason), lastEvent, terminalStatus, err)
			return
		}
		log.Infof("codex websockets: upstream disconnected session=%s auth=%s url=%s session_object=%s reason=%s is_terminal=false err=%v", sessionStr, strings.TrimSpace(authID), strings.TrimSpace(wsURL), sessionKind, strings.TrimSpace(reason), err)
		return
	}
	if lastEvent != "" {
		log.Infof("codex websockets: upstream disconnected session=%s auth=%s url=%s session_object=%s reason=%s last_event=%s is_terminal=%t", sessionStr, strings.TrimSpace(authID), strings.TrimSpace(wsURL), sessionKind, strings.TrimSpace(reason), lastEvent, terminalStatus)
		return
	}
	log.Infof("codex websockets: upstream disconnected session=%s auth=%s url=%s session_object=%s reason=%s is_terminal=false", sessionStr, strings.TrimSpace(authID), strings.TrimSpace(wsURL), sessionKind, strings.TrimSpace(reason))
}

// CloseCodexWebsocketSessionsForAuthID closes all active Codex upstream websocket sessions
// associated with the supplied auth ID.
func CloseCodexWebsocketSessionsForAuthID(authID string, reason string) {
	CloseCodexWebsocketSessionsForAuthIDThroughEpoch(authID, reason, 0)
}

func CloseCodexWebsocketSessionsForAuthIDThroughEpoch(authID, reason string, registrationEpoch uint64) {
	CloseCodexWebsocketSessionsForManager(authID, reason, registrationEpoch, nil)
}

func CloseCodexWebsocketSessionsForManager(authID, reason string, registrationEpoch uint64, manager *cliproxyauth.Manager) {
	closeCodexWebsocketSessionsInStoreForAuthID(globalCodexWebsocketSessionStore, codexWebsocketAuthOwner{authID: authID, epoch: registrationEpoch, manager: weak.Make(manager)}, reason)
}

func closeCodexWebsocketSessionsInStoreForAuthID(store *codexWebsocketSessionStore, removed codexWebsocketAuthOwner, reason string) {
	if strings.TrimSpace(removed.authID) == "" || store == nil {
		return
	}
	if strings.TrimSpace(reason) == "" {
		reason = "auth_removed"
	}
	store.mu.Lock()
	sessions := maps.Clone(store.sessions)
	var ephemeral []*codexWebsocketSession
	for sess, owner := range store.ephemeralDevices {
		if removed.includes(owner) {
			ephemeral = append(ephemeral, sess)
			delete(store.ephemeralDevices, sess)
		}
	}
	if len(store.ephemeralDevices) == 0 {
		store.ephemeralDevices = nil
	}
	store.mu.Unlock()

	for _, sess := range ephemeral {
		closeCodexWebsocketSession(sess, reason)
	}
	for sessionID, sess := range sessions {
		if sess == nil {
			continue
		}
		retired, detached := sess.detachForRemoval(&removed)
		if retired {
			store.mu.Lock()
			if store.sessions[sessionID] == sess {
				delete(store.sessions, sessionID)
			}
			store.mu.Unlock()
		}
		detached.close(sess, reason)
	}
}
