package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	log "github.com/sirupsen/logrus"
)

func (e *CodexWebsocketsExecutor) ExecuteStream(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (_ *cliproxyexecutor.StreamResult, err error) {
	authID := ""
	if auth != nil {
		authID = auth.ID
	}
	log.Debugf("Executing Codex Websockets stream request with auth ID: %s, model: %s", authID, req.Model)
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = helps.WithCodexCommentaryPolicy(ctx, e.cfg)
	// Standalone SDK calls may downgrade a rejected WS upgrade to HTTP.
	// Share the original logical turn across those two physical attempts.
	if auth.IsActiveCodexFileCredential() && cliproxyauth.CodexTurnSourceFromContext(ctx) == nil {
		ctx = cliproxyauth.WithCodexTurnSource(ctx, []string{"codex"}, req, opts)
	}
	if opts.Alt == "responses/compact" {
		return nil, statusErr{code: http.StatusBadRequest, msg: "streaming not supported for /responses/compact"}
	}

	baseModel := thinking.ParseSuffix(req.Model).ModelName
	isCompat, errExpand := e.expandCodexResponsesCompaction(auth, &req, &opts, baseModel)
	if errExpand != nil {
		return nil, statusErr{code: http.StatusBadRequest, msg: errExpand.Error()}
	}
	if e.shouldCompactCompatResponsesTrigger(isCompat, req, opts) {
		sess := e.namedSession(executionSessionIDFromOptions(opts), true)
		var conn *websocket.Conn
		if sess != nil {
			// A preceding turn may still be preparing or waiting for its 101.
			sess.reqMu.Lock()
			defer e.releaseCompactionSession(sess)
			conn = sess.compactionConn(auth, opts.WebsocketRegistration)
		}
		res, errCompact := e.CodexExecutor.executeCodexResponsesCompactionStream(ctx, auth, req, opts)
		if errCompact == nil && conn != nil && sess.compactionConn(auth, opts.WebsocketRegistration) == conn {
			e.invalidateUpstreamConnWithoutDisconnectNotify(sess, conn, "local_compaction", nil)
		}
		return res, errCompact
	}

	reporter := helps.NewExecutorUsageReporter(ctx, e, baseModel, auth)
	defer reporter.TrackFailure(ctx, &err)

	executionSessionID := executionSessionIDFromOptions(opts)
	var sess *codexWebsocketSession
	isEphemeralSession := false
	if executionSessionID != "" {
		sess = e.getOrCreateSession(executionSessionID)
		if sess != nil {
			sess.reqMu.Lock()
		}
	} else {
		isEphemeralSession = true
		sess = newEphemeralCodexWebsocketSession()
	}
	if sess != nil {
		sess.connMu.Lock()
		sess.recoverTransport = cliproxyexecutor.DownstreamWebsocket(ctx)
		sess.turnContext = ctx
		sess.connMu.Unlock()
	}
	streamSessionLocked := sess != nil && !isEphemeralSession
	unlockStreamSession := func() {
		if sess != nil && streamSessionLocked {
			sess.reqMu.Unlock()
			streamSessionLocked = false
		}
	}

	prepared, err := e.prepareCodexWebsocketStream(ctx, auth, req, opts, sess)
	if err != nil {
		unlockStreamSession()
		return nil, codexWebsocketTurnEventID(err, req.Payload)
	}
	if prepared.upstreamModel != "" && prepared.upstreamModel != baseModel {
		reporter.SetUpstreamModel(prepared.upstreamModel)
	}
	from := prepared.from
	responseFormat := prepared.responseFormat
	to := prepared.to
	preserveNativeOutput := prepared.preserveNativeOutput
	originalPayload := prepared.originalPayload
	clientBody := prepared.clientBody
	wsURL := prepared.wsURL
	wsHeaders := prepared.wsHeaders
	useSIWC := prepared.useSIWC
	replayScope := prepared.replayScope
	optimizeMultiAgentV2 := prepared.optimizeMultiAgentV2
	multiAgentV2Conflict := prepared.multiAgentV2Conflict
	reporter.SetTranslatedReasoningEffort(clientBody, to.String())

	var authLabel, authType, authValue string
	if auth != nil {
		authLabel = auth.Label
		authType, authValue = auth.AccountInfo()
	}

	wsReqBody := frameCodexWebsocketRequestBody(clientBody)
	wsReqLog := helps.UpstreamRequestLog{
		URL:       wsURL,
		Method:    "WEBSOCKET",
		Headers:   wsHeaders.Clone(),
		Body:      prepared.sessionInstructions.LogBody(wsReqBody),
		Provider:  e.Identifier(),
		AuthID:    authID,
		AuthLabel: authLabel,
		AuthType:  authType,
		AuthValue: authValue,
	}
	helps.RecordAPIWebsocketRequest(ctx, e.cfg, wsReqLog)

	var conn *websocket.Conn
	var closer *websocketConnectionCloser
	var respHS *http.Response
	var errDial error
	dialCtx := ctx
	if isEphemeralSession && prepared.device.policy.Enabled {
		release, errTrack := e.trackEphemeralDevice(ctx, sess, prepared.device.authOwner())
		if errTrack != nil {
			return nil, errTrack
		}
		// The stream reader releases ownership when it drains or disconnects.
		// Early setup errors leave no reader to perform that cleanup.
		unlockStreamSession = release
		defer func() {
			if err != nil {
				release()
			}
		}()
	}
	deviceConnectionBound := (prepared.device.policy.Enabled || sess.lastHandshakeUsedDevice()) && strings.TrimSpace(ojson.GetBytesNoCopy(clientBody, "previous_response_id").String()) != ""
	if cliproxyexecutor.RequiredUpstreamWebsocket(ctx) || prepared.sessionInstructions.ConnectionBound() || deviceConnectionBound {
		conn, closer = existingCodexWebsocketSessionConn(sess, authID, wsURL, executionProxyURL(ctx, sess.effectiveConfig(authID, e.cfg), auth), useSIWC, prepared.device)
		if conn == nil {
			unlockStreamSession()
			if errConn := prepared.sessionInstructions.OnConnection(nil); errConn != nil {
				return nil, codexWebsocketTurnEventID(errConn, originalPayload)
			}
			if cliproxyexecutor.DownstreamWebsocket(ctx) && sess != nil {
				sess.activeMu.Lock()
				lost := cliproxyexecutor.IsUpstreamWebsocketTurnError(sess.terminalErr)
				sess.activeMu.Unlock()
				if lost {
					// The socket this continuation refers to was lost, not replaced.
					return nil, &cliproxyexecutor.UpstreamWebsocketTurnError{FullContextRequired: true}
				}
			}
			return nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
		}
	} else {
		dialCtx = cliproxyexecutor.WithUpstreamAttemptTracker(ctx)
		conn, closer, respHS, errDial = e.ensureUpstreamConnWithSIWC(dialCtx, auth, sess, authID, wsURL, wsHeaders, useSIWC, prepared.device)
	}
	var upstreamHeaders http.Header
	if respHS != nil {
		upstreamHeaders = respHS.Header.Clone()
	}
	if errDial != nil {
		if cliproxyexecutor.IsUpstreamWebsocketTurnError(errDial) {
			unlockStreamSession()
			return nil, codexWebsocketTurnEventID(errDial, originalPayload)
		}
		bodyErr := recordWebsocketDialFailure(ctx, e.cfg, wsReqLog, respHS, errDial)
		if respHS != nil && respHS.StatusCode == http.StatusUpgradeRequired {
			unlockStreamSession()
			if opts.ExecutionLifecycle == nil && !cliproxyexecutor.DownstreamWebsocket(ctx) {
				if !prepared.device.registrationCurrent() {
					return nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
				}
				return e.CodexExecutor.ExecuteStream(ctx, auth, req, opts)
			}
			if cliproxyexecutor.UpstreamAttempted(dialCtx) {
				cliproxyexecutor.MarkUpstreamAttempt(ctx)
			}
			return nil, statusErr{code: respHS.StatusCode, msg: string(bodyErr)}
		}
		if cliproxyexecutor.UpstreamAttempted(dialCtx) {
			cliproxyexecutor.MarkUpstreamAttempt(ctx)
		}
		if respHS != nil && respHS.StatusCode > 0 {
			unlockStreamSession()
			return nil, newCodexStatusErrWithHeadersAndCooling(respHS.StatusCode, respHS.Header, bodyErr, e.modelLevelCooling())
		}
		unlockStreamSession()
		return nil, errDial
	}
	if errConn := prepared.sessionInstructions.OnConnection(conn); errConn != nil {
		unlockStreamSession()
		return nil, codexWebsocketTurnEventID(errConn, originalPayload)
	}
	if errBind := sess.bindExecutionLifecycle(opts, conn, closer, req.Model); errBind != nil {
		unlockStreamSession()
		closeWebsocketAfterBindFailure(sess, conn, closer)
		return nil, errBind
	}
	recordAPIWebsocketHandshake(ctx, e.cfg, respHS)
	reporter.StartResponseTTFT()

	if sess == nil {
		logCodexWebsocketConnected(executionSessionID, authID, wsURL)
	}

	var readCh chan codexWebsocketRead
	if sess != nil {
		readCh = sess.activateWithRegistration(conn, prepared.device.codexWebsocketRegistration)
	}
	restoreMultiAgentV2 := !multiAgentV2Conflict && (optimizeMultiAgentV2 || sess.isMultiAgentV2Optimized(conn))

	if sess != nil && !isEphemeralSession && cliproxyexecutor.DownstreamWebsocket(ctx) {
		if errLoss := cliproxyexecutor.WebsocketInputLossError(ctx); errLoss != nil {
			sess.clearActive(conn, readCh)
			unlockStreamSession()
			return nil, codexWebsocketTurnEventID(errLoss, originalPayload)
		}
	}
	var started bool
	var errSend error
	prepared.sessionReceipt, started, errSend = writeCodexWebsocketCreate(ctx, sess, conn, wsReqBody, prepared.sessionInstructions, prepared.device)
	if errSend != nil {
		if !started {
			sess.clearActive(conn, readCh)
			unlockStreamSession()
			if isEphemeralSession {
				closeCodexWebsocketSession(sess, "request_cancelled")
			}
			return nil, errSend
		}
		errSend = mapCodexWebsocketWriteError(sess, conn, errSend)
		helps.RecordAPIWebsocketError(ctx, e.cfg, "send", errSend)
		if sess != nil && !isEphemeralSession && cliproxyexecutor.DownstreamWebsocket(ctx) {
			// A failed write may still have delivered the create: never send it again.
			errSend = codexWebsocketTurnEventID(codexWebsocketTurnTransportError(errSend), originalPayload)
			if cliproxyexecutor.IsUpstreamWebsocketTurnError(errSend) {
				// The reader may not see the failure before the invalidation: record the loss
				// so the next continuation answers 409 instead of requiring a replay.
				sess.markTerminalError(conn, errSend)
				e.invalidateUpstreamConn(sess, conn, "send_error", errSend)
				sess.clearActive(conn, readCh)
				sess.reqMu.Unlock()
				return nil, errSend
			}
		}
		if sess != nil && !isEphemeralSession {
			if cliproxyexecutor.RequiredUpstreamWebsocket(ctx) || deviceConnectionBound {
				e.invalidateUpstreamConnWithoutDisconnectNotify(sess, conn, "send_error", errSend)
				sess.clearActive(conn, readCh)
				sess.reqMu.Unlock()
				if !shouldRetryCodexWebsocketSend(errSend) {
					return nil, errSend
				}
				return nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
			}
			e.invalidateUpstreamConn(sess, conn, "send_error", errSend)
			if !shouldRetryCodexWebsocketSend(errSend) {
				sess.clearActive(conn, readCh)
				sess.reqMu.Unlock()
				return nil, errSend
			}

			if errConn := prepared.sessionInstructions.OnConnection(nil); errConn != nil {
				sess.clearActive(conn, readCh)
				unlockStreamSession()
				return nil, codexWebsocketTurnEventID(errConn, originalPayload)
			}

			// Retry once with a new websocket connection for the same execution session.
			connRetry, closerRetry, respHSRetry, errDialRetry := e.ensureUpstreamConnWithSIWC(ctx, auth, sess, authID, wsURL, wsHeaders, useSIWC, prepared.device)
			if errDialRetry != nil || connRetry == nil {
				_ = recordWebsocketDialRetryFailure(ctx, e.cfg, wsReqLog, respHSRetry, errDialRetry)
				sess.clearActive(conn, readCh)
				sess.reqMu.Unlock()
				return nil, errDialRetry
			}
			previousConn, previousReadCh := conn, readCh
			conn = connRetry
			closer = closerRetry
			if errBind := sess.bindExecutionLifecycle(opts, conn, closer, req.Model); errBind != nil {
				clearRetryActiveState(sess, previousConn, previousReadCh)
				sess.reqMu.Unlock()
				closeWebsocketAfterBindFailure(sess, conn, closer)
				return nil, errBind
			}
			readCh = sess.activateWithRegistration(conn, prepared.device.codexWebsocketRegistration)
			restoreMultiAgentV2 = !multiAgentV2Conflict && (optimizeMultiAgentV2 || sess.isMultiAgentV2Optimized(conn))
			wsReqBodyRetry := frameCodexWebsocketRequestBody(clientBody)
			helps.RecordAPIWebsocketRequest(ctx, e.cfg, helps.UpstreamRequestLog{
				URL:       wsURL,
				Method:    "WEBSOCKET",
				Headers:   wsHeaders.Clone(),
				Body:      prepared.sessionInstructions.LogBody(wsReqBodyRetry),
				Provider:  e.Identifier(),
				AuthID:    authID,
				AuthLabel: authLabel,
				AuthType:  authType,
				AuthValue: authValue,
			})
			recordAPIWebsocketHandshake(ctx, e.cfg, respHSRetry)
			reporter.StartResponseTTFT()
			var errSendRetry error
			prepared.sessionReceipt, started, errSendRetry = writeCodexWebsocketCreate(ctx, sess, conn, wsReqBodyRetry, prepared.sessionInstructions, prepared.device)
			if !started {
				sess.clearActive(conn, readCh)
				unlockStreamSession()
				return nil, errSendRetry
			}
			if errSendRetry != nil {
				errSendRetry = mapCodexWebsocketWriteError(sess, conn, errSendRetry)
				helps.RecordAPIWebsocketError(ctx, e.cfg, "send_retry", errSendRetry)
				e.invalidateUpstreamConn(sess, conn, "send_error", errSendRetry)
				sess.clearActive(conn, readCh)
				sess.reqMu.Unlock()
				return nil, errSendRetry
			}
			wsReqBody = wsReqBodyRetry
		} else {
			if sess != nil {
				e.invalidateUpstreamConn(sess, conn, "send_error", errSend)
				sess.clearActive(conn, readCh)
				if isEphemeralSession {
					closeCodexWebsocketSession(sess, "send_error")
				}
			} else {
				logCodexWebsocketDisconnected(executionSessionID, authID, wsURL, "send_error", errSend)
				if closer != nil {
					_ = closer.Close()
				}
			}
			return nil, errSend
		}
	}

	if optimizeMultiAgentV2 || multiAgentV2Conflict {
		sess.setMultiAgentV2Optimized(conn, optimizeMultiAgentV2 && !multiAgentV2Conflict)
	}

	if input := cliproxyexecutor.WebsocketInputFromContext(ctx); input != nil && e.cfg != nil && (e.cfg.Codex.ResponseSteering || e.cfg.CodexResponseSteering) {
		return e.streamCodexDuplex(ctx, auth, req, opts, sess, conn, readCh, input, prepared, reporter, upstreamHeaders, unlockStreamSession), nil
	}

	buffering := e.cfg != nil && e.cfg.Codex.StreamBootstrapBuffering
	var bootstrapTimeout time.Duration
	var bootstrapStart time.Time
	var exhaustionLogged bool
	if buffering {
		bootstrapTimeout = e.cfg.Codex.StreamBootstrapTimeoutDuration()
		bootstrapStart = nowCodexBootstrap()
	}

	claudeInputTokens := helps.NewClaudeInputTokenState(from, to, responseFormat, originalPayload)
	var param any
	outputItemsByIndex := make(map[int64][]byte)
	var outputItemsFallback [][]byte

	var bufferedChunks []cliproxyexecutor.StreamChunk
	// bufferedFrames counts every websocket message read during bootstrap, including the ones the
	// loop skips, so a peer that only sends frames the loop ignores cannot keep the window open.
	bufferedFrames := 0
	bufferedBytes := 0
	var initialChunks []cliproxyexecutor.StreamChunk
	immediateTerminal := false
	immediateIncomplete := false
	// bootstrapTerminalErr holds a non-overload terminal failure seen while buffering. It is
	// delivered as an in-stream chunk after the buffered handshake so downstream behaviour stays
	// identical to the unbuffered path instead of silently turning into a credential failover.
	var bootstrapTerminalErr error
	sawOutputDelta := false
	responseOwner := codexWebsocketResponseOwner{enabled: prepared.device.policy.Enabled}

	if buffering {
		for {
			if ctx != nil && ctx.Err() != nil {
				if sess != nil {
					sess.clearActive(conn, readCh)
					unlockStreamSession()
					if isEphemeralSession {
						closeCodexWebsocketSession(sess, "context_done")
					}
				} else {
					_ = closer.Close()
				}
				return nil, ctx.Err()
			}
			readEvent := readCodexWebsocketEvent(ctx, sess, conn, readCh)
			msgType, payload, errRead := readEvent.msgType, readEvent.payload, readEvent.err()
			if errRead != nil {
				mappedErr := codexWebsocketTurnEventID(mapCodexWebsocketReadError(errRead), originalPayload)
				if sess != nil {
					e.invalidateUpstreamConn(sess, conn, "read_error", mappedErr)
					sess.clearActive(conn, readCh)
					unlockStreamSession()
					if isEphemeralSession {
						closeCodexWebsocketSession(sess, "read_error")
					}
				} else {
					logCodexWebsocketDisconnected(executionSessionID, authID, wsURL, "read_error", mappedErr)
					_ = closer.Close()
				}
				helps.RecordAPIWebsocketError(ctx, e.cfg, "read", mappedErr)
				reporter.PublishFailure(ctx, mappedErr)
				return nil, mappedErr
			}
			// Count every message ReadMessage returns, including the ones this loop goes on to skip,
			// so a peer sending only skippable text frames still closes the window. Control frames
			// are not counted: the websocket library answers ping and pong inside ReadMessage and
			// never returns them, so only the read deadline bounds a peer that sends nothing else.
			// windowOpen is carried into the skip branches below rather than breaking here, because
			// this message has not been processed yet and dropping it would lose a token, or a
			// terminal event, from the turn.
			bufferedFrames++
			timeSinceStart := nowCodexBootstrap().Sub(bootstrapStart)
			timeoutReached := bootstrapTimeout > 0 && timeSinceStart >= bootstrapTimeout
			windowOpen := bufferedFrames <= codexBootstrapMaxBufferedFrames && !timeoutReached
			if !windowOpen && !exhaustionLogged {
				exhaustionLogged = true
				exhausted := "frame budget"
				if timeoutReached {
					exhausted = "time budget"
				}
				helps.LogWithRequestID(ctx).Debugf("codex websockets executor: bootstrap %s exhausted after %d messages read / %v; this message will be released", exhausted, bufferedFrames, timeSinceStart)
			}
			if msgType != websocket.TextMessage {
				if msgType == websocket.BinaryMessage {
					errBinary := fmt.Errorf("codex websockets executor: unexpected binary message")
					if sess != nil {
						e.invalidateUpstreamConn(sess, conn, "unexpected_binary", errBinary)
						sess.clearActive(conn, readCh)
						unlockStreamSession()
						if isEphemeralSession {
							closeCodexWebsocketSession(sess, "unexpected_binary")
						}
					} else {
						logCodexWebsocketDisconnected(executionSessionID, authID, wsURL, "unexpected_binary", errBinary)
						_ = closer.Close()
					}
					helps.RecordAPIWebsocketError(ctx, e.cfg, "unexpected_binary", errBinary)
					reporter.PublishFailure(ctx, errBinary)
					return nil, errBinary
				}
				// No window check here: ReadMessage only ever returns text or binary, and binary
				// returned just above, so nothing reaches this line. The empty-payload skip below
				// is the reachable one and does consult the window.
				continue
			}

			payload = bytes.TrimSpace(payload)
			if len(payload) == 0 {
				if !windowOpen {
					break
				}
				continue
			}
			helps.AppendCodexAPIWebsocketResponse(ctx, e.cfg, payload)
			disposition := responseOwner.observe(readEvent)
			if disposition != codexCurrentResponse && !codexWebsocketCredentialFailure(payload, e.modelLevelCooling()) {
				if disposition == codexPriorResponse {
					chunks := codexPriorResponseChunks(ctx, payload)
					chunkBytes := len(payload)
					for _, chunk := range chunks {
						chunkBytes += len(chunk.Payload)
					}
					if windowOpen && bufferedBytes+chunkBytes <= codexBootstrapMaxBufferedBytes {
						bufferedBytes += chunkBytes
						bufferedChunks = append(bufferedChunks, chunks...)
						continue
					}
					initialChunks = chunks
					break
				}
				err := codexUnattributedWebsocketResponse()
				e.invalidateUpstreamConnWithoutDisconnectNotify(sess, conn, "unattributed_response", err)
				sess.clearActive(conn, readCh)
				unlockStreamSession()
				reporter.PublishFailure(ctx, err)
				if cliproxyexecutor.DownstreamWebsocket(ctx) {
					initialChunks = codexPriorResponseChunks(ctx, payload)
					bootstrapTerminalErr = err
					break
				}
				return nil, err
			}
			if disposition == codexCurrentResponse {
				observeCodexTokenEvent(reporter, payload)
				helps.EmitWebSocketResponseEvent(ctx, opts, auth, e.Identifier(), req.Model, payload)
				payload = helps.RestoreCodexMultiAgentV2Response(payload, restoreMultiAgentV2)
			}

			if wsErr, ok := parseCodexWebsocketErrorWithCooling(payload, e.modelLevelCooling()); ok {
				if sess != nil {
					if timeoutReached && len(bufferedChunks) > 0 && !cliproxyexecutor.DownstreamWebsocket(ctx) {
						e.invalidateUpstreamConn(sess, conn, "upstream_error", wsErr)
					} else {
						e.invalidateUpstreamConnWithoutDisconnectNotify(sess, conn, "upstream_error", wsErr)
					}
					sess.clearActive(conn, readCh)
					unlockStreamSession()
				} else {
					logCodexWebsocketDisconnected(executionSessionID, authID, wsURL, "upstream_error", wsErr)
					_ = closer.Close()
				}
				if errClearReplay := clearCodexReasoningReplayOnWebsocketError(ctx, replayScope, payload); errClearReplay != nil {
					if isEphemeralSession {
						closeCodexWebsocketSession(sess, "replay_clear_error")
					}
					helps.RecordAPIWebsocketError(ctx, e.cfg, "replay_clear_error", errClearReplay)
					reporter.PublishFailure(ctx, errClearReplay)
					return nil, errClearReplay
				}
				helps.RecordAPIWebsocketError(ctx, e.cfg, "upstream_error", wsErr)
				reporter.PublishFailure(ctx, wsErr)
				if timeoutReached {
					helps.LogWithRequestID(ctx).Debugf("codex websockets executor: bootstrap error after %d messages read / %v, time budget exhausted; delivering in-stream", bufferedFrames, timeSinceStart)
					bootstrapTerminalErr = wsErr
					break
				}
				if isEphemeralSession {
					closeCodexWebsocketSession(sess, "upstream_error")
				}
				return nil, wsErr
			}
			if streamErr, terminalBody, ok := codexTerminalFailureErrWithCooling(payload, e.modelLevelCooling()); ok {
				// A transient capacity or usage-limit rejection during bootstrap is retried on
				// another credential, so the downstream websocket session must survive this
				// upstream teardown. Notifying the disconnect here (or when no buffered payload
				// chunk precedes the error) would close the client connection before the retry
				// can deliver anything.
				overloadFailover := isCodexOverloadBootstrapFailure(terminalBody)
				usageLimitFailover := isCodexUsageLimitError(terminalBody)
				failoverPending := overloadFailover || usageLimitFailover
				if failoverPending && timeoutReached {
					failoverPending = false
					helps.LogWithRequestID(ctx).Debugf("codex websockets executor: bootstrap overload rejection after %d messages read / %v, time budget exhausted; delivering in-stream", bufferedFrames, timeSinceStart)
				}
				notifyDisconnect := !failoverPending && len(bufferedChunks) > 0 && !cliproxyexecutor.DownstreamWebsocket(ctx)
				if sess != nil {
					if notifyDisconnect {
						e.invalidateUpstreamConn(sess, conn, "terminal_failure", streamErr)
					} else {
						e.invalidateUpstreamConnWithoutDisconnectNotify(sess, conn, "terminal_failure", streamErr)
					}
					sess.clearActive(conn, readCh)
					unlockStreamSession()
				} else {
					logCodexWebsocketDisconnected(executionSessionID, authID, wsURL, "terminal_failure", streamErr)
					_ = closer.Close()
				}
				if errClearReplay := clearCodexReasoningReplayOnInvalidSignature(ctx, replayScope, streamErr.StatusCode(), terminalBody); errClearReplay != nil {
					if isEphemeralSession {
						closeCodexWebsocketSession(sess, "replay_clear_error")
					}
					helps.RecordAPIWebsocketError(ctx, e.cfg, "replay_clear_error", errClearReplay)
					reporter.PublishFailure(ctx, errClearReplay)
					return nil, errClearReplay
				}
				helps.RecordAPIWebsocketError(ctx, e.cfg, "upstream_error", streamErr)
				reporter.PublishFailure(ctx, streamErr)
				if failoverPending {
					if isEphemeralSession {
						closeCodexWebsocketSession(sess, "bootstrap_overload")
					}
					// Fail the attempt before the downstream headers are committed so the
					// conductor can transparently retry on another credential, and report the
					// status the upstream refused to put on the wire.
					helps.LogWithRequestID(ctx).Debugf("codex websockets executor: bootstrap overload rejection after %d messages read, failing over", bufferedFrames)
					if overloadFailover {
						if streamErr.StatusCode() == http.StatusTooManyRequests && streamErr.RetryAfter() != nil {
							return nil, streamErr
						}
						return nil, newCodexBootstrapOverloadErrWithRetryAfter(terminalBody, streamErr.RetryAfter())
					}
					return nil, streamErr
				}
				bootstrapTerminalErr = streamErr
				break
			}

			prepared.sessionReceipt.Observe(payload)
			eventType := ojson.GetBytesNoCopy(payload, "type").String()
			if prepared.device.root != (helps.CodexSessionRoot{}) && (eventType == "response.created" || isCodexTerminalEventType(eventType)) {
				sess.rememberResponseRoot(conn, ojson.GetBytesNoCopy(payload, "response.id").String(), prepared.device.root)
			}
			isTerminalEvent := eventType == "response.completed" || eventType == "response.done" || eventType == "response.incomplete" || eventType == "response.failed" || eventType == "error"
			if helps.HasMeaningfulCodexOutputDelta(payload) {
				sawOutputDelta = true
			}
			if helps.IsCodexTerminalEmptyIncomplete(payload, len(outputItemsByIndex)+len(outputItemsFallback), sawOutputDelta) {
				streamErr := newCodexEmptyIncompleteStreamError()
				helps.RecordAPIWebsocketError(ctx, e.cfg, "upstream_error", streamErr)
				reporter.PublishFailure(ctx, streamErr)
				if sess != nil {
					e.invalidateUpstreamConn(sess, conn, "terminal_empty_incomplete", streamErr)
					sess.clearActive(conn, readCh)
					unlockStreamSession()
				} else if closer != nil {
					_ = closer.Close()
				}
				bootstrapTerminalErr = streamErr
				break
			}
			if eventType == "response.output_item.done" {
				collectCodexOutputItemDone(payload, outputItemsByIndex, &outputItemsFallback)
			}
			completedPayload := payload
			if eventType == "response.completed" || eventType == "response.done" || eventType == "response.incomplete" {
				completedPayload = normalizeCodexWebsocketCompletion(completedPayload)
				if !preserveNativeOutput {
					completedPayload = patchCodexCompletedOutput(completedPayload, outputItemsByIndex, outputItemsFallback)
				}
				if eventType != "response.incomplete" {
					cacheCodexReasoningReplayFromCompleted(replayScope, completedPayload)
				}
				if detail, ok := helps.ParseCodexUsageWithOutputItems(completedPayload, outputItemsByIndex, outputItemsFallback); ok {
					reporter.Publish(ctx, detail)
				} else {
					reporter.EnsurePublished(ctx)
				}
				publishCodexImageToolUsageWithOutputItems(ctx, reporter, clientBody, completedPayload, outputItemsByIndex, outputItemsFallback)
			}

			var currentChunks [][]byte
			if cliproxyexecutor.DownstreamWebsocket(ctx) {
				if eventType == "response.completed" || eventType == "response.done" || eventType == "response.incomplete" {
					payload = completedPayload
				}
				downstreamPayload := helps.EnsureResponsesUsageDetails(payload)
				currentChunks = [][]byte{downstreamPayload}
			} else {
				payload = normalizeCodexWebsocketCompletion(payload)
				if eventType == "response.completed" || eventType == "response.done" || eventType == "response.incomplete" {
					payload = completedPayload
				}
				line := encodeCodexWebsocketAsSSE(payload)
				currentChunks = helps.TranslateStreamWithClaudeInputTokens(ctx, to, responseFormat, req.Model, originalPayload, clientBody, line, &param, claudeInputTokens)
			}

			// !isTerminalEvent is redundant against the closed allow-list, which admits no terminal
			// type, and the empty-payload rule cannot fire on a payload already known non-empty. It
			// stays as the guard a reader expects to find, and its SSE counterpart is !terminalSuccess.
			if windowOpen && isCodexBootstrapBufferableEvent(eventType, payload) && !isTerminalEvent {
				frameBytes := len(payload)
				for i := range currentChunks {
					frameBytes += len(currentChunks[i])
				}
				if bufferedBytes+frameBytes <= codexBootstrapMaxBufferedBytes {
					bufferedBytes += frameBytes
					for _, chunk := range currentChunks {
						bufferedChunks = append(bufferedChunks, cliproxyexecutor.StreamChunk{Payload: chunk})
					}
					continue
				}
				helps.LogWithRequestID(ctx).Debugf("codex websockets executor: bootstrap byte limit reached after %d messages / %d bytes, releasing stream without overload probing", bufferedFrames, bufferedBytes)
			}

			for _, chunk := range currentChunks {
				initialChunks = append(initialChunks, cliproxyexecutor.StreamChunk{Payload: chunk})
			}
			if isTerminalEvent {
				immediateTerminal = true
				immediateIncomplete = eventType == "response.incomplete"
			}
			break
		}
	}

	chanCapacity := len(bufferedChunks) + len(initialChunks)
	if bootstrapTerminalErr != nil || (immediateIncomplete && len(initialChunks) == 0) {
		chanCapacity++
	}
	out := make(chan cliproxyexecutor.StreamChunk, chanCapacity)
	for _, chunk := range bufferedChunks {
		out <- chunk
	}
	for _, chunk := range initialChunks {
		chunk.Incomplete = immediateIncomplete
		out <- chunk
	}
	if immediateIncomplete && len(initialChunks) == 0 {
		out <- cliproxyexecutor.StreamChunk{Incomplete: true}
	}
	if bootstrapTerminalErr != nil {
		if isEphemeralSession {
			closeCodexWebsocketSession(sess, "bootstrap_terminal_error")
		}
		// The upstream connection was already invalidated and released in the terminal-failure
		// branch above, so only the buffered payloads plus the in-stream error remain to emit.
		out <- cliproxyexecutor.StreamChunk{Err: bootstrapTerminalErr}
		close(out)
		return &cliproxyexecutor.StreamResult{Headers: upstreamHeaders, Chunks: out}, nil
	}
	if immediateTerminal {
		if sess != nil {
			sess.clearActive(conn, readCh)
			unlockStreamSession()
			if isEphemeralSession {
				closeCodexWebsocketSession(sess, "completed")
			}
		} else {
			logCodexWebsocketDisconnected(executionSessionID, authID, wsURL, "completed", nil)
			if errClose := closer.Close(); errClose != nil {
				log.Errorf("codex websockets executor: close websocket error: %v", errClose)
			}
		}
		close(out)
		return &cliproxyexecutor.StreamResult{Headers: upstreamHeaders, Chunks: out}, nil
	}

	emittedPayload := len(bufferedChunks) > 0 || len(initialChunks) > 0

	go func() {
		terminateReason := "completed"
		var terminateErr error

		defer close(out)
		defer func() {
			if sess != nil {
				sess.clearActive(conn, readCh)
				unlockStreamSession()
				if isEphemeralSession {
					closeCodexWebsocketSession(sess, terminateReason)
				}
				return
			}
			logCodexWebsocketDisconnected(executionSessionID, authID, wsURL, terminateReason, terminateErr)
			if errClose := closer.Close(); errClose != nil {
				log.Errorf("codex websockets executor: close websocket error: %v", errClose)
			}
		}()

		send := func(chunk cliproxyexecutor.StreamChunk) bool {
			if ctx == nil {
				out <- chunk
				return true
			}
			select {
			case out <- chunk:
				return true
			case <-ctx.Done():
				return false
			}
		}

		for {
			if ctx != nil && ctx.Err() != nil {
				terminateReason = "context_done"
				terminateErr = ctx.Err()
				_ = send(cliproxyexecutor.StreamChunk{Err: ctx.Err()})
				return
			}
			readEvent := readCodexWebsocketEvent(ctx, sess, conn, readCh)
			msgType, payload, errRead := readEvent.msgType, readEvent.payload, readEvent.err()
			if errRead != nil {
				if sess != nil && ctx != nil && ctx.Err() != nil {
					terminateReason = "context_done"
					terminateErr = ctx.Err()
					_ = send(cliproxyexecutor.StreamChunk{Err: ctx.Err()})
					return
				}
				mappedErr := codexWebsocketTurnEventID(mapCodexWebsocketReadError(errRead), originalPayload)
				terminateReason = "read_error"
				terminateErr = mappedErr
				helps.RecordAPIWebsocketError(ctx, e.cfg, "read", mappedErr)
				reporter.PublishFailure(ctx, mappedErr)
				_ = send(cliproxyexecutor.StreamChunk{Err: mappedErr})
				return
			}
			if msgType != websocket.TextMessage {
				if msgType == websocket.BinaryMessage {
					unexpectedErr := fmt.Errorf("codex websockets executor: unexpected binary message")
					terminateReason = "unexpected_binary"
					terminateErr = unexpectedErr
					helps.RecordAPIWebsocketError(ctx, e.cfg, "unexpected_binary", unexpectedErr)
					reporter.PublishFailure(ctx, unexpectedErr)
					if sess != nil {
						e.invalidateUpstreamConn(sess, conn, "unexpected_binary", unexpectedErr)
					}
					_ = send(cliproxyexecutor.StreamChunk{Err: unexpectedErr})
					return
				}
				continue
			}

			payload = bytes.TrimSpace(payload)
			if len(payload) == 0 {
				continue
			}
			helps.AppendCodexAPIWebsocketResponse(ctx, e.cfg, payload)
			disposition := responseOwner.observe(readEvent)
			if disposition != codexCurrentResponse && !codexWebsocketCredentialFailure(payload, e.modelLevelCooling()) {
				if disposition == codexPriorResponse {
					for _, chunk := range codexPriorResponseChunks(ctx, payload) {
						if !send(chunk) {
							return
						}
						emittedPayload = true
					}
					continue
				}
				terminateReason = "unattributed_response"
				terminateErr = codexUnattributedWebsocketResponse()
				reporter.PublishFailure(ctx, terminateErr)
				e.invalidateUpstreamConnWithoutDisconnectNotify(sess, conn, "unattributed_response", terminateErr)
				for _, chunk := range codexPriorResponseChunks(ctx, payload) {
					if !send(chunk) {
						return
					}
				}
				_ = send(cliproxyexecutor.StreamChunk{Err: terminateErr})
				return
			}
			if disposition == codexCurrentResponse {
				observeCodexTokenEvent(reporter, payload)
				helps.EmitWebSocketResponseEvent(ctx, opts, auth, e.Identifier(), req.Model, payload)
				payload = helps.RestoreCodexMultiAgentV2Response(payload, restoreMultiAgentV2)
			}

			if wsErr, ok := parseCodexWebsocketErrorWithCooling(payload, e.modelLevelCooling()); ok {
				terminateReason = "upstream_error"
				terminateErr = wsErr
				// A downstream websocket already receives this error through the stream.
				// Its handler owns closure after the Manager records the result. A second
				// disconnect notification can cancel it while this buffered error still
				// awaits consumption, losing the credential failure or cooldown.
				// Preserve notifications for direct subscribers after output; before
				// output the conductor may still fail over to another credential.
				if sess != nil {
					e.invalidateUpstreamConnWithoutDisconnectNotify(sess, conn, "upstream_error", wsErr)
					sess.clearActive(conn, readCh)
					unlockStreamSession()
				}
				if errClearReplay := clearCodexReasoningReplayOnWebsocketError(ctx, replayScope, payload); errClearReplay != nil {
					terminateErr = errClearReplay
					helps.RecordAPIWebsocketError(ctx, e.cfg, "replay_clear_error", errClearReplay)
					reporter.PublishFailure(ctx, errClearReplay)
					_ = send(cliproxyexecutor.StreamChunk{Err: errClearReplay})
					if emittedPayload && !cliproxyexecutor.DownstreamWebsocket(ctx) {
						sess.notifyUpstreamDisconnect(wsErr)
					}
					return
				}
				helps.RecordAPIWebsocketError(ctx, e.cfg, "upstream_error", wsErr)
				reporter.PublishFailure(ctx, wsErr)
				_ = send(cliproxyexecutor.StreamChunk{Err: wsErr})
				if emittedPayload && !cliproxyexecutor.DownstreamWebsocket(ctx) {
					sess.notifyUpstreamDisconnect(wsErr)
				}
				return
			}
			if streamErr, terminalBody, ok := codexTerminalFailureErrWithCooling(payload, e.modelLevelCooling()); ok {
				terminateReason = "upstream_error"
				terminateErr = streamErr
				// Let the downstream websocket consume its error before closing; direct
				// subscribers retain the notification, as in the upstream error branch.
				if sess != nil {
					e.invalidateUpstreamConnWithoutDisconnectNotify(sess, conn, "terminal_failure", streamErr)
					sess.clearActive(conn, readCh)
					unlockStreamSession()
				}
				if errClearReplay := clearCodexReasoningReplayOnInvalidSignature(ctx, replayScope, streamErr.StatusCode(), terminalBody); errClearReplay != nil {
					terminateErr = errClearReplay
					helps.RecordAPIWebsocketError(ctx, e.cfg, "replay_clear_error", errClearReplay)
					reporter.PublishFailure(ctx, errClearReplay)
					_ = send(cliproxyexecutor.StreamChunk{Err: errClearReplay})
					if emittedPayload && !cliproxyexecutor.DownstreamWebsocket(ctx) {
						sess.notifyUpstreamDisconnect(streamErr)
					}
					return
				}
				helps.RecordAPIWebsocketError(ctx, e.cfg, "upstream_error", streamErr)
				reporter.PublishFailure(ctx, streamErr)
				_ = send(cliproxyexecutor.StreamChunk{Err: streamErr})
				if emittedPayload && !cliproxyexecutor.DownstreamWebsocket(ctx) {
					sess.notifyUpstreamDisconnect(streamErr)
				}
				return
			}

			prepared.sessionReceipt.Observe(payload)
			eventType := ojson.GetBytesNoCopy(payload, "type").String()
			if prepared.device.root != (helps.CodexSessionRoot{}) && (eventType == "response.created" || isCodexTerminalEventType(eventType)) {
				sess.rememberResponseRoot(conn, ojson.GetBytesNoCopy(payload, "response.id").String(), prepared.device.root)
			}
			isTerminalEvent := eventType == "response.completed" || eventType == "response.done" || eventType == "response.incomplete" || eventType == "response.failed" || eventType == "error"
			if helps.HasMeaningfulCodexOutputDelta(payload) {
				sawOutputDelta = true
			}
			if helps.IsCodexTerminalEmptyIncomplete(payload, len(outputItemsByIndex)+len(outputItemsFallback), sawOutputDelta) {
				streamErr := newCodexEmptyIncompleteStreamError()
				helps.RecordAPIResponseError(ctx, e.cfg, streamErr)
				reporter.PublishFailure(ctx, streamErr)
				if sess != nil {
					e.invalidateUpstreamConn(sess, conn, "terminal_empty_incomplete", streamErr)
					unlockStreamSession()
				}
				_ = send(cliproxyexecutor.StreamChunk{Err: streamErr})
				terminateReason = "terminal_empty_incomplete"
				terminateErr = streamErr
				return
			}
			if eventType == "response.output_item.done" {
				collectCodexOutputItemDone(payload, outputItemsByIndex, &outputItemsFallback)
			}
			completedPayload := payload
			if eventType == "response.completed" || eventType == "response.done" || eventType == "response.incomplete" {
				completedPayload = normalizeCodexWebsocketCompletion(completedPayload)
				if !preserveNativeOutput {
					completedPayload = patchCodexCompletedOutput(completedPayload, outputItemsByIndex, outputItemsFallback)
				}
				if eventType != "response.incomplete" {
					cacheCodexReasoningReplayFromCompleted(replayScope, completedPayload)
				}
				if detail, ok := helps.ParseCodexUsageWithOutputItems(completedPayload, outputItemsByIndex, outputItemsFallback); ok {
					reporter.Publish(ctx, detail)
				} else {
					reporter.EnsurePublished(ctx)
				}
				publishCodexImageToolUsageWithOutputItems(ctx, reporter, clientBody, completedPayload, outputItemsByIndex, outputItemsFallback)
			}

			if cliproxyexecutor.DownstreamWebsocket(ctx) {
				if eventType == "response.completed" || eventType == "response.done" || eventType == "response.incomplete" {
					payload = completedPayload
				}
				downstreamPayload := helps.EnsureResponsesUsageDetails(payload)
				if !send(cliproxyexecutor.StreamChunk{Payload: downstreamPayload, Incomplete: eventType == "response.incomplete"}) {
					terminateReason = "context_done"
					terminateErr = ctx.Err()
					return
				}
				emittedPayload = true
				if isTerminalEvent {
					return
				}
				continue
			}

			payload = normalizeCodexWebsocketCompletion(payload)
			if eventType == "response.completed" || eventType == "response.done" || eventType == "response.incomplete" {
				payload = completedPayload
			}
			eventType = ojson.GetBytesNoCopy(payload, "type").String()
			isIncomplete := eventType == "response.incomplete"
			line := encodeCodexWebsocketAsSSE(payload)
			chunks := helps.TranslateStreamWithClaudeInputTokens(ctx, to, responseFormat, req.Model, originalPayload, clientBody, line, &param, claudeInputTokens)
			for i := range chunks {
				if !send(cliproxyexecutor.StreamChunk{Payload: chunks[i], Incomplete: isIncomplete}) {
					terminateReason = "context_done"
					terminateErr = ctx.Err()
					return
				}
				emittedPayload = true
			}
			if isIncomplete && len(chunks) == 0 {
				if !send(cliproxyexecutor.StreamChunk{Incomplete: true}) {
					terminateReason = "context_done"
					terminateErr = ctx.Err()
					return
				}
			}
			if isTerminalEvent || eventType == "response.completed" || eventType == "response.done" || eventType == "response.incomplete" {
				return
			}
		}
	}()

	return &cliproxyexecutor.StreamResult{Headers: upstreamHeaders, Chunks: out}, nil
}

// codexWebsocketPrepared contains the request pipeline output shared by the
// ordinary per-response stream and subsequent creates on a duplex connection.
type codexWebsocketPrepared struct {
	from                 sdktranslator.Format
	responseFormat       sdktranslator.Format
	to                   sdktranslator.Format
	preserveNativeOutput bool
	originalPayload      []byte
	clientBody           []byte
	upstreamModel        string
	wsURL                string
	wsHeaders            http.Header
	useSIWC              bool
	device               codexWebsocketDeviceSnapshot
	replayScope          codexReasoningReplayScope
	optimizeMultiAgentV2 bool
	multiAgentV2Conflict bool
	sessionInstructions  helps.CodexInstructionTurn
	sessionReceipt       helps.CodexInstructionReceipt

	// Immutable pre-payload JSON value for duplex inheritance; never rebuild from clientBody.
	// An empty Go string means absent, not an explicitly empty JSON string.
	unconfiguredInstructions string
}

func (e *CodexWebsocketsExecutor) prepareCodexWebsocketStream(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, sessions ...*codexWebsocketSession) (*codexWebsocketPrepared, error) {
	var sess *codexWebsocketSession
	if len(sessions) > 0 {
		sess = sessions[0]
	}
	return e.prepareCodexWebsocketStreamWithDevice(ctx, auth, req, opts, sess, nil)
}

// Only an active duplex supplies a frozen device policy; ordinary attempts
// always resolve against the selected credential and current configuration.
func (e *CodexWebsocketsExecutor) prepareCodexWebsocketStreamWithDevice(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, sess *codexWebsocketSession, frozen *helps.CodexDevicePolicy, inherited ...helps.CodexSessionRoot) (*codexWebsocketPrepared, error) {
	if errPrev := rejectSyntheticCompactionPreviousResponseID(ctx, req.Payload); errPrev != nil {
		return nil, errPrev
	}
	baseModel := thinking.ParseSuffix(req.Model).ModelName
	sourceReq, sourceOpts := req, opts
	isCompat, errExpand := e.expandCodexResponsesCompaction(auth, &req, &opts, baseModel)
	if errExpand != nil {
		return nil, statusErr{code: http.StatusBadRequest, msg: errExpand.Error()}
	}
	apiKey, baseURL := codexCredsForRequest(ctx, auth, opts.Headers)
	if errSIWC := ensureCodexSIWCCredentialsForRequest(ctx, auth, apiKey, opts.Headers); errSIWC != nil {
		return nil, errSIWC
	}
	useSIWC := codexUseSIWCForRequest(ctx, auth, opts.Headers)
	if baseURL == "" {
		if useSIWC {
			baseURL = defaultOpenAISIWCBaseURL
		} else {
			baseURL = "https://chatgpt.com/backend-api/codex"
		}
	}
	var err error
	from := opts.SourceFormat
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	preserveNativeOutput := helps.IsNativeCodexRequest(req.Payload, opts)
	to := sdktranslator.FromString("codex")
	originalPayloadSource := req.Payload
	if len(opts.OriginalRequest) > 0 {
		originalPayloadSource = opts.OriginalRequest
	}
	originalPayload := originalPayloadSource
	targetModel := resolveResponsesSignatureTargetModel(baseModel, req, opts)
	originalTranslated, body, updatesChanged, err := translateCodexRequestPairWithUpdateIntentContext(ctx, from, to, targetModel, originalPayload, req.Payload, true, isCompat)
	if err != nil {
		return nil, err
	}
	originalTranslated = helps.SetStringIfDifferent(originalTranslated, "model", baseModel)
	doc := ojson.NewDoc(body)
	if shouldPreserveFullCodexOpenAIInclude(ctx, auth, baseURL, opts.Headers) {
		originalTranslated = helps.PreserveCodexOpenAIResponsesInclude(originalTranslated, originalPayload, from)
		helps.PreserveCodexOpenAIResponsesIncludeDoc(doc, req.Payload, from)
	}
	normalizeCodexOutputBudgetDoc(doc)
	helps.SetStringIfDifferentDoc(doc, "model", baseModel)

	if err = helps.ApplyRequestThinkingDoc(doc, req, opts, from.String(), to.String(), e.Identifier(), updatesChanged); err != nil {
		return nil, err
	}

	instructionsResult := ojson.GetBytesNoCopy(req.Payload, "instructions")
	hasExplicitInstructions := instructionsResult.Exists() && strings.TrimSpace(instructionsResult.String()) != ""
	ctx = helps.WithPayloadFinalizer(ctx, helps.NewPayloadFinalizer(e.cfg, "codex-websockets", baseModel, to.String(), "", originalTranslated, req, opts, auth))
	helps.SetStringIfDifferentDoc(doc, "model", baseModel)
	ensureWebSearchToolForHistoryDoc(doc, opts.Headers)
	// Do not let a built-in empty default become caller-provided on the next turn.
	hadUnconfiguredInstructions := doc.Get("instructions").Exists()
	if !useSIWC {
		normalizeCodexInstructionsDoc(doc, preserveNativeOutput)
		if e.cfg == nil || e.cfg.DisableImageGeneration == config.DisableImageGenerationOff {
			checkModel := req.Model
			if strings.TrimSpace(checkModel) == "" {
				checkModel = baseModel
			}
			ensureImageGenerationToolDoc(doc, checkModel, auth, opts.Headers)
			if !codexAuthUsesAPIKey(auth) {
				normalizeCodexImageGenerationToolsDoc(doc)
			}
		}
	}
	normalizeCodexWebsocketParallelToolCallsDoc(doc, opts.Headers)
	helps.NormalizeCodexToolSchemasDoc(doc)
	multiAgentV2Conflict := helps.HasCodexMultiAgentV2NamespaceConflictDoc(doc)
	optimizeMultiAgentV2 := helps.OptimizeCodexMultiAgentV2RequestForAuthDoc(doc, ctx, opts.Headers, e.cfg, auth, isCompat)
	httpURL := strings.TrimSuffix(baseURL, "/") + "/responses"
	var devicePolicy helps.CodexDevicePolicy
	if frozen != nil {
		devicePolicy = *frozen
		if !e.deviceResolver.CompatibleFrozenAuth(devicePolicy, auth, useSIWC, httpURL) {
			return nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
		}
	} else {
		var retired bool
		devicePolicy, retired = e.resolveStreamDeviceAttempt(ctx, auth, useSIWC, httpURL)
		if retired {
			return nil, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
		}
	}
	replayOwner := codexReplayOwner{policy: devicePolicy, auth: auth, route: httpURL}
	replayScope, _, errReplay := applyCodexReasoningReplayCacheRequiredDoc(ctx, from, req, opts, doc, replayOwner)
	if errReplay != nil {
		return nil, errReplay
	}
	sanitizeOpenAIResponsesReasoningEncryptedContentWithCompatModelAndBaseURLDoc(ctx, "codex websockets executor", doc, isCompat, targetModel, baseURL)

	wsURL, err := buildCodexResponsesWebsocketURL(httpURL)
	if err != nil {
		return nil, err
	}

	wsHeaders, _, errPromptCache := applyCodexPromptCacheHeadersWithContextDoc(ctx, from, req, doc, opts.Headers)
	if errPromptCache != nil {
		return nil, errPromptCache
	}
	helps.SanitizeCodexInputItemIDsDoc(doc)
	// Retain explicit clearing intent before SIWC removes empty instructions.
	// The outbound body still follows SIWC cleanup; only inheritance keeps the value.
	var unconfiguredInstructions string
	if hadUnconfiguredInstructions {
		unconfiguredInstructions = strings.Clone(doc.Get("instructions").Raw)
	}
	if useSIWC {
		applyCodexSIWCWebsocketBodyRulesDoc(doc, hasExplicitInstructions, cliproxyexecutor.Options{KeepTopLevelEffort: thinking.HasThinkingSuffix(req.Model)})
	}
	if errDevice := devicePolicy.ValidateInput(req.Payload); errDevice != nil {
		return nil, errDevice
	}
	if errDevice := devicePolicy.ApplyDoc(doc, false, body); errDevice != nil {
		return nil, errDevice
	}
	var parentRoot helps.CodexSessionRoot
	if len(inherited) > 0 {
		parentRoot = inherited[0]
	}
	fp, errIdentity := prepareCodexWebsocketIdentity(ctx, devicePolicy, sourceReq, sourceOpts, sess, parentRoot)
	if errIdentity != nil {
		return nil, errIdentity
	}
	if errSession := devicePolicy.ApplySessionDoc(doc, fp.sessionIDs, body); errSession != nil {
		return nil, errSession
	}
	sessionInstructions, errSession := e.prepareSessionInstructions(ctx, doc, auth, req, opts, sess, wsURL, useSIWC, devicePolicy, fp)
	if errSession != nil {
		return nil, errSession
	}
	helps.FinalizePayloadDoc(ctx, doc)
	body = doc.Bytes()
	if errDevice := devicePolicy.ValidateInput(body); errDevice != nil {
		return nil, errDevice
	}
	if errMarker := helps.ValidateCodexSessionInstructionMarker(body, from); errMarker != nil {
		return nil, errMarker
	}
	if errParent := fp.checkFinalParent(sess, doc, sourceReq.Payload); errParent != nil {
		return nil, errParent
	}
	if errFinal := sessionInstructions.CheckFinal(body); errFinal != nil {
		return nil, errFinal
	}
	upstreamModel := strings.TrimSpace(doc.Get("model").String())
	wsHeaders = applyCodexWebsocketAttemptHeaders(ctx, wsHeaders, auth, apiKey, e.cfg, preserveNativeOutput, useSIWC, devicePolicy, fp.sessionIDs, opts.Headers)
	applyCodexRoutingHint(ctx, wsHeaders, auth, upstreamModel, body, opts.Headers)
	applyCodexModelHeaderRules(wsHeaders, upstreamModel, devicePolicy.UsesSessionHeaderRules())
	helps.FinalizeCodexWebsocketHeaders(wsHeaders)
	if errValidate := helps.ValidateCodexHostedImageGenerationDoc(doc, wsHeaders, e.cfg, !useSIWC && !codexAuthUsesAPIKey(auth)); errValidate != nil {
		return nil, errValidate
	}

	device := newCodexWebsocketDeviceSnapshot(devicePolicy, devicePolicy.IdentityForHandshake(doc, wsHeaders, apiKey), auth)
	device.codexWebsocketConversation = fp
	device.sessionIDs.TurnID, device.sessionIDs.StartedMS = "", 0
	if devicePolicy.Enabled {
		device.registrationChecker = opts.WebsocketRegistration
	}
	return &codexWebsocketPrepared{
		from:                 from,
		responseFormat:       responseFormat,
		to:                   to,
		preserveNativeOutput: preserveNativeOutput,
		originalPayload:      originalPayload,
		clientBody:           body,
		upstreamModel:        upstreamModel,
		wsURL:                wsURL,
		wsHeaders:            wsHeaders,
		useSIWC:              useSIWC,
		device:               device,
		replayScope:          replayScope,
		optimizeMultiAgentV2: optimizeMultiAgentV2,
		multiAgentV2Conflict: multiAgentV2Conflict,
		sessionInstructions:  sessionInstructions,

		unconfiguredInstructions: unconfiguredInstructions,
	}, nil
}
