package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"io"
	"log"
	"net/http"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	appconstant "github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	appmodel "github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/pkg/wsmanager"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relay/mediainput"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

const responsesWSEventTypeResponseCreate = "response.create"

// ResponsesWSRequestRunner executes the existing authentication and rate-limit
// middleware around one complete request, without a second HTTP connection.
type ResponsesWSRequestRunner func(*http.Request, string, middleware.ResponsesWSConnectionPin, func(*gin.Context) *types.NewAPIError) *types.NewAPIError

type responsesWSCreateEvent struct {
	Type     string          `json:"type"`
	EventID  string          `json:"event_id,omitempty"`
	StreamID json.RawMessage `json:"stream_id,omitempty"`
	Generate json.RawMessage `json:"generate,omitempty"`
	Request  json.RawMessage `json:"response,omitempty"`
}

type responsesWSCreateRequest struct {
	EventID  string
	Request  dto.OpenAIResponsesRequest
	Body     []byte
	Generate json.RawMessage
	StreamID string
}

type responsesWSErrorEvent struct {
	WindowRetry string             `json:"__newapi_window_retry,omitempty"`
	Type        string             `json:"type"`
	Status      int                `json:"status"`
	EventID     string             `json:"event_id,omitempty"`
	StreamID    string             `json:"stream_id,omitempty"`
	ResponseID  string             `json:"response_id,omitempty"`
	Error       *types.OpenAIError `json:"error"`
}

type responsesWSMessage struct {
	kind int
	body []byte
	err  error
}

// responsesWSControl is a client control event (response.cancel) whose
// envelope the read loop already parsed.
type responsesWSControl struct {
	body              []byte
	eventID, streamID string
}

type responsesWSInterrupt struct {
	Type       string `json:"type"`
	ResponseID string `json:"response_id"`
	Mode       string `json:"mode"`
	StreamID   string `json:"stream_id,omitempty"`
}

// Only the request worker reads or changes billing state. Socket readers pass
// bounded messages to it; cancellation never performs an independent refund.
type responsesWSCallState struct {
	traffic     common.Traffic
	inbox       chan responsesWSMessage
	controls    chan responsesWSControl
	interrupts  chan responsesWSInterrupt
	done        chan struct{}
	settling    bool // guarded by session.stateMu
	closeAfter  bool
	closeReason string
}

type responsesWSSession struct {
	ctx            context.Context
	lease          *wsmanager.ResponsesSession
	socketClose    sync.Once
	writeTimeout   time.Duration
	client         *websocket.Conn
	runner         ResponsesWSRequestRunner
	request        *http.Request
	requestID      string
	nextEventIndex int
	workers        sync.WaitGroup

	clientWriteMu sync.Mutex
	targetWriteMu sync.Mutex
	connectionMu  sync.Mutex
	target        *websocket.Conn
	unregister    func()
	stateMu       sync.Mutex
	current       *responsesWSCallState

	// These fields belong to the serial request worker and describe the actual
	// established connection. Per-request token/user data is never stored here.
	lastResponseID       string
	lockedModel          string
	lockedChannelID      int
	lockedGroup          string
	lockedKey            string
	lockedKeyIndex       int
	lockedContext        map[appconstant.ContextKey]any
	lockedRoute          dto.AdvancedCustomRoute
	lockedPolicy         *relaychannel.NewAPIPolicyConnection
	interruptUnsupported bool
}

func ResponsesWebSocketHelper(c *gin.Context, client *websocket.Conn, runner ResponsesWSRequestRunner, admitted ...*wsmanager.ResponsesSession) *types.NewAPIError {
	var lease *wsmanager.ResponsesSession
	if len(admitted) > 0 {
		lease = admitted[0]
	}
	if lease == nil {
		var err error
		lease, err = wsmanager.LocalResponses.Open(c.Request.Context(), c.GetInt("id"))
		if err != nil {
			return types.NewError(err, types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
		}
		defer lease.Release()
	}
	cfg := lease.Settings()
	ctx := common.WithRequestBodyLimitMiB(lease.Context(), cfg.ClientMessageMiB)
	s := &responsesWSSession{ctx: ctx, lease: lease, writeTimeout: cfg.WriteTimeout(), client: client, runner: runner,
		request: c.Request.Clone(ctx), requestID: c.GetString(common.RequestIdKey)}
	if s.requestID == "" {
		s.requestID = common.NewRequestId()
	}
	client.SetReadLimit(int64(common.RequestBodyLimitMiB(ctx)) << 20)
	stopClose := context.AfterFunc(s.ctx, s.closeSockets)
	lease.Upgraded()
	defer func() {
		stopClose()
		lease.Close("client_closed")
		s.closeSockets()
		s.workers.Wait()
	}()

	for {
		_, message, err := client.ReadMessage()
		if err != nil {
			return nil
		}
		envelope, streamID, err := parseResponsesWSEnvelope(message)
		eventType := envelope.Type
		if err != nil {
			s.sendError(envelope.EventID, streamID, newResponsesWSInvalidRequestError(err))
			continue
		}
		if eventType == "response.interrupt" {
			var control responsesWSInterrupt
			if common.Unmarshal(message, &control) != nil || control.ResponseID == "" || len(control.ResponseID) > 512 {
				s.sendError(envelope.EventID, streamID, newResponsesWSInvalidRequestError(errors.New("invalid interrupt response_id")))
				continue
			}
			control.StreamID = streamID
			if state := s.getCurrent(); state != nil {
				state.traffic.ClientIn.Add(int64(len(message)))
				// An interrupt racing the terminal must get a reply even if the
				// worker has already left its receive loop.
				select {
				case state.interrupts <- control:
					continue
				case <-state.done:
				case <-s.ctx.Done():
					return nil
				}
			}
			s.rejectInterrupt(control, "response_not_active")
			continue
		}
		if eventType != responsesWSEventTypeResponseCreate {
			// Controls are owned by the active request too. In particular a cancel
			// arriving during authentication must not precede its upstream create.
			state := s.getCurrent()
			if eventType != "response.cancel" || state == nil {
				s.sendError(envelope.EventID, streamID, newResponsesWSInvalidRequestError(fmt.Errorf("unsupported websocket event %q", eventType)))
				continue
			}
			select {
			case state.controls <- responsesWSControl{body: message, eventID: envelope.EventID, streamID: streamID}:
			case <-state.done:
			case <-s.ctx.Done():
				return nil
			default:
				s.sendError(envelope.EventID, streamID, newResponsesWSInvalidRequestError(errors.New("a response control event is already pending")))
			}
			continue
		}
		state := &responsesWSCallState{
			inbox: make(chan responsesWSMessage), controls: make(chan responsesWSControl, 1),
			interrupts: make(chan responsesWSInterrupt), done: make(chan struct{}),
		}
		if !s.tryReserveCurrent(state) {
			if s.ctx.Err() != nil {
				return nil
			}
			s.sendError(envelope.EventID, streamID, types.NewErrorWithStatusCode(errors.New("another response.create is already in progress on this websocket connection"), types.ErrorCodeInvalidRequest, http.StatusConflict, types.ErrOptionWithSkipRetry()))
			continue
		}
		requestID := fmt.Sprintf("%s-ws-%d", s.requestID, s.nextEventIndex)
		s.nextEventIndex++
		s.workers.Go(func() { s.runRequest(state, message, envelope, streamID, requestID) })
	}
}

func (s *responsesWSSession) runRequest(state *responsesWSCallState, message []byte, envelope responsesWSCreateEvent, streamID string, requestID string) {
	state.traffic.ClientIn.Store(int64(len(message)))
	state.traffic.AccessURL = common.TrafficOrigin(s.request)
	create, parseErr := normalizeResponsesWSCreateEvent(message, envelope, streamID)
	var apiErr *types.NewAPIError
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("responses websocket request panic request=%s: %v\n%s", requestID, recovered, debug.Stack())
			apiErr = types.NewError(fmt.Errorf("responses websocket request panic: %v", recovered), types.ErrorCodeBadResponse, types.ErrOptionWithSkipRetry())
			state.closeAfter = true
		}
		var outgoing *responsesWSMessage
		if apiErr != nil {
			if body, err := buildResponsesWSErrorPayload(envelope.EventID, streamID, apiErr); err == nil {
				outgoing = &responsesWSMessage{kind: websocket.TextMessage, body: body}
			}
		}
		s.clientWriteMu.Lock()
		s.stateMu.Lock()
		if outgoing != nil {
			if err := s.client.SetWriteDeadline(time.Now().Add(s.writeTimeout)); err != nil {
				state.closeAfter = true
			} else if err := s.client.WriteMessage(outgoing.kind, outgoing.body); err != nil {
				state.closeAfter = true
			} else {
				state.traffic.ClientOut.Add(int64(len(outgoing.body)))
			}
		}
		s.current = nil
		if state.closeAfter {
			if state.closeReason == "" {
				state.closeReason = "transport_error"
			}
			s.lease.Close(state.closeReason)
		} else {
			s.lease.EndTurn()
		}
		close(state.done)
		s.stateMu.Unlock()
		s.clientWriteMu.Unlock()
		appmodel.RecordRelayTraffic(&state.traffic, apiErr != nil || state.closeAfter)
	}()
	request := s.request.Clone(common.WithWebSocketTraffic(s.ctx, &state.traffic))
	requestBody := create.Body
	if parseErr != nil {
		requestBody = []byte(`{}`)
	}
	request.Body = io.NopCloser(bytes.NewReader(requestBody))
	request.ContentLength = int64(len(requestBody))
	request.Header.Set("Content-Type", "application/json")
	apiErr = s.runner(request, requestID, middleware.ResponsesWSConnectionPin{ChannelID: s.lockedChannelID, Key: s.lockedKey, KeyIndex: s.lockedKeyIndex}, func(c *gin.Context) *types.NewAPIError {
		if parseErr != nil {
			return newResponsesWSInvalidRequestError(parseErr)
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(create.Body))
		c.Request.ContentLength = int64(len(create.Body))
		return s.runCall(c, state, create)
	})
	if apiErr != nil && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden) {
		state.closeAfter = true
		state.closeReason = "authorization"
	}
}

func (s *responsesWSSession) runCall(c *gin.Context, state *responsesWSCallState, create responsesWSCreateRequest) (apiErr *types.NewAPIError) {
	common.ClearCodexUpstreamError(c)
	common.ClearCodexDispatchDiagnostic(c)
	modelName := create.Request.Model
	started := time.Now()
	var info *relaycommon.RelayInfo
	var ingressRecord []relaycommon.RequestPluginRecord
	var ingressSteps []relaycommon.RequestPluginStep
	var socketErr *types.NewAPIError
	billingPrepared := false
	var finishWindowBilling func(bool)
	var retryPayload []byte
	defer func() {
		err := apiErr
		if err == nil {
			err = socketErr
		}
		requestplugin.Report(c, types.RelayFormatOpenAIResponses, info, ingressRecord, err)
	}()
	defer func() {
		if recovered := recover(); recovered != nil {
			apiErr = types.NewError(fmt.Errorf("responses websocket call panic: %v", recovered), types.ErrorCodeBadResponse, types.ErrOptionWithSkipRetry())
			state.closeAfter = true
		}
		if info == nil && modelName != "" {
			info = relaycommon.GenRelayInfoResponses(c, &create.Request)
			info.SetRequestPluginIngress(ingressSteps, ingressRecord)
			info.OriginModelName, info.StartTime = modelName, started
		}
		if info != nil {
			if info.ChannelMeta == nil {
				info.InitChannelMeta(c)
			}
			info.LastError = apiErr
		}
		if apiErr != nil {
			perfmetrics.RecordRelaySample(info, false, 0, nil)
		}
		perfmetrics.RecordRelayError(c, info, apiErr)
		// Settlement already marks the request policy successful, and nothing
		// reads a termination decision after this point on the WebSocket path,
		// so neither policy record belongs here.
		if info != nil && billingPrepared {
			apiErr = RefundFailedRequestBilling(c, info, apiErr)
		}
		if finishWindowBilling != nil {
			finishWindowBilling(apiErr == nil)
		}
	}()
	if modelName == "" {
		return newResponsesWSInvalidRequestError(errors.New("model is required"))
	}
	if s.lockedModel != "" && modelName != s.lockedModel {
		return newResponsesWSInvalidRequestError(fmt.Errorf("responses websocket connection is locked to model %q", s.lockedModel))
	}
	common.SetContextKey(c, appconstant.ContextKeyOriginalModel, modelName)
	var changed bool
	changed, ingressSteps, ingressRecord, apiErr = requestplugin.SocketIngress(c, types.RelayFormatOpenAIResponses)
	if apiErr != nil {
		return apiErr
	}
	if changed {
		if apiErr = reloadResponsesWSCreate(c, &create); apiErr != nil {
			return apiErr
		}
	}
	// generate is an envelope field, deliberately absent from the HTTP DTO.
	c.Set("responses_websocket_prewarm", string(create.Generate) == "false")
	if apiErr = checkResponsesWSModelAccess(c, modelName); apiErr != nil {
		return apiErr
	}
	common.SetContextKey(c, appconstant.ContextKeyRequestStartTime, time.Now())

	if s.lockedChannelID != 0 {
		if apiErr = s.restoreConnectionContext(c, modelName); apiErr != nil {
			return apiErr
		}
		c.Set("use_channel", []string{fmt.Sprint(s.lockedChannelID)})
		info = relaycommon.GenRelayInfoResponses(c, &create.Request)
		info.SetRequestPluginIngress(ingressSteps, ingressRecord)
		info.IsStream = true
		common.SetContextKey(c, appconstant.ContextKeyIsStream, true)
		finishWindowBilling, apiErr = prepareResponsesWSWindow(c, info)
		if apiErr != nil {
			return apiErr
		}
		if apiErr = PrepareRequestBilling(c, info); apiErr != nil {
			return apiErr
		}
		billingPrepared = true
		var payload []byte
		payload, apiErr = buildResponsesWSCreatePayload(c, info, create.Request, create.Generate, create.StreamID)
		if apiErr != nil {
			return apiErr
		}
		if info.WindowBilling != nil {
			retryPayload = payload
		}
		if writeErr := s.writeCreate(c, info, payload); writeErr != nil {
			state.closeAfter = true
			return writeErr
		}
	} else {
		retry := &service.RetryParam{Ctx: c, TokenGroup: common.GetContextKeyString(c, appconstant.ContextKeyUsingGroup), ModelName: modelName, RequestPath: c.Request.URL.Path, Retry: common.GetPointer(0)}
		for retry.GetRetry()+len(retry.FullWSChannels) <= common.RetryTimes {
			common.ClearCodexUpstreamError(c)
			common.ClearCodexDispatchDiagnostic(c)
			var channel *appmodel.Channel
			channel, apiErr = selectResponsesWSChannel(c, modelName, retry)
			if apiErr != nil {
				return apiErr
			}
			used := c.GetStringSlice("use_channel")
			c.Set("use_channel", append(used, fmt.Sprint(channel.Id)))
			if info == nil {
				info = relaycommon.GenRelayInfoResponses(c, &create.Request)
				info.SetRequestPluginIngress(ingressSteps, ingressRecord)
				info.IsStream = true
				common.SetContextKey(c, appconstant.ContextKeyIsStream, true)
				finishWindowBilling, apiErr = prepareResponsesWSWindow(c, info)
				if apiErr != nil {
					return apiErr
				}
				if apiErr = PrepareRequestBilling(c, info); apiErr != nil {
					return apiErr
				}
				billingPrepared = true
			} else {
				if len(retry.FullWSChannels) > 0 {
					finishWindowBilling, apiErr = prepareResponsesWSWindow(c, info)
					if apiErr != nil {
						return apiErr
					}
				}
				info.PriceData.GroupRatioInfo = helper.HandleGroupRatio(c, info)
				if apiErr = service.PrepareTieredBillingForSelectedGroup(c, info); apiErr != nil {
					return apiErr
				}
			}
			info.RetryIndex = retry.GetRetry() + len(retry.FullWSChannels)
			var payload []byte
			payload, apiErr = buildResponsesWSCreatePayload(c, info, create.Request, create.Generate, create.StreamID)
			if apiErr != nil {
				return apiErr
			}
			adaptor := GetAdaptor(info.ApiType)
			adaptor.Init(info)
			if limitErr := s.lease.BeginDial(channel.Id); limitErr != nil {
				apiErr = types.NewErrorWithStatusCode(limitErr, types.ErrorCodeDoRequestFailed, http.StatusTooManyRequests)
				if errors.Is(limitErr, wsmanager.ErrChannelLimit) && service.ShouldRetryRelayError(c, apiErr, common.RetryTimes-info.RetryIndex) {
					// No upstream frame was sent. Keep this priority eligible for a peer,
					// and spend one retry without penalizing the full channel's health.
					if retry.FullWSChannels == nil {
						retry.FullWSChannels = make(map[int]bool)
					}
					retry.FullWSChannels[channel.Id] = true
					continue
				}
				types.ErrOptionWithSkipRetry()(apiErr)
				return apiErr
			}
			handshakeTimeout := time.Duration(s.lease.Settings().HandshakeSeconds) * time.Second
			target, dialErr := relaychannel.DialResponsesWebSocket(adaptor, c, info, handshakeTimeout)
			if dialErr != nil {
				s.lease.FinishDial(false)
				if canceled := s.ctx.Err(); canceled != nil {
					return types.NewError(canceled, types.ErrorCodeDoRequestFailed, types.ErrOptionWithSkipRetry())
				}
				apiErr = service.NormalizeViolationFeeError(types.NewError(dialErr, types.ErrorCodeDoRequestFailed))
				service.ResetStatusCode(apiErr, c.GetString("status_code_mapping"))
				info.LastError = apiErr
				retryAllowed := service.ShouldRetryRelayError(c, apiErr, common.RetryTimes-info.RetryIndex)
				service.ProcessChannelError(c, *types.NewChannelError(channel.Id, channel.Type, channel.Name, channel.ChannelInfo.IsMultiKey, info.ApiKey, channel.GetAutoBan()), apiErr)
				if retryAllowed {
					retry.IncreaseRetry()
					continue
				}
				return apiErr
			}
			if !s.setTarget(target) {
				s.lease.FinishDial(false)
				return types.NewError(context.Canceled, types.ErrorCodeBadResponse, types.ErrOptionWithSkipRetry())
			}
			s.lockedPolicy = relaychannel.CaptureNewAPIPolicyConnection(c)
			s.interruptUnsupported = c.GetBool("codex_interrupt_unsupported")
			if info.WindowBilling != nil {
				retryPayload = payload
			}
			if writeErr := s.writeCreate(c, info, payload); writeErr != nil {
				state.closeAfter = true
				return writeErr
			}
			s.lockedModel, s.lockedChannelID, s.lockedGroup = modelName, channel.Id, info.UsingGroup
			s.lockedKey, s.lockedKeyIndex = info.ApiKey, info.ChannelMultiKeyIndex
			s.lockedRoute, _ = channel.GetOtherSettings().AdvancedCustom.MatchPathForModel(c.Request.URL.Path, modelName)
			s.lockedContext = make(map[appconstant.ContextKey]any)
			for _, key := range []appconstant.ContextKey{
				appconstant.ContextKeyChannelId, appconstant.ContextKeyChannelName, appconstant.ContextKeyChannelType,
				appconstant.ContextKeyChannelCreateTime, appconstant.ContextKeyChannelSetting, appconstant.ContextKeyChannelOtherSetting,
				appconstant.ContextKeyChannelParamOverride, appconstant.ContextKeyChannelHeaderOverride, appconstant.ContextKeyChannelOrganization,
				appconstant.ContextKeyChannelAutoBan, appconstant.ContextKeyChannelModelMapping, appconstant.ContextKeyChannelStatusCodeMapping,
				appconstant.ContextKeyChannelIsMultiKey, appconstant.ContextKeyChannelMultiKeyIndex, appconstant.ContextKeyChannelKey, appconstant.ContextKeyChannelBaseUrl,
			} {
				if value, ok := c.Get(string(key)); ok {
					s.lockedContext[key] = value
				}
			}
			s.registerChannelClose(channel.Id)
			s.startTargetReader(target)
			apiErr = nil
			break
		}
		if apiErr != nil {
			return apiErr
		}
	}

	s.lockedPolicy.Bind(c)
	policyTerminated := false
	defer func() { state.closeAfter = state.closeAfter || policyTerminated }()
	socket := requestplugin.ResponsesSocket(c, info, func(body []byte) {
		if err := s.writeCallClient(state, websocket.TextMessage, body); err != nil {
			s.shutdown()
		}
	})
	if socket != nil {
		defer func() { socket.Finish(); socketErr = socket.Stopped() }()
	}
	accumulator := service.NewResponsesUsageAccumulator(info)
	if s.lockedPolicy != nil {
		accumulator.RequireReceipt()
	}
	info.StreamStatus = relaycommon.NewStreamStatus()
	c.Set("responses_stream_status", info.StreamStatus)
	timeout := time.Duration(appconstant.StreamingTimeout) * time.Second
	if seconds := s.lease.Settings().StreamSeconds; seconds > 0 {
		timeout = time.Duration(seconds) * time.Second
	}
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	idle := time.NewTimer(timeout)
	defer idle.Stop()
	accepted := false
	var pendingControl []byte
	var sentControl []byte
	var responseID string
	var createdID string
	interrupted := false
	cancelSent := false
	for {
		select {
		case incoming := <-state.inbox:
			state.traffic.UpstreamIn.Add(int64(len(incoming.body)))
			idle.Reset(timeout)
			if incoming.err != nil {
				info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonScannerErr, incoming.err)
				state.closeAfter = true
				state.closeReason = "upstream_closed"
				ConsumeResponsesQuota(c, info, accumulator.Finish())
				return nil
			}
			// Retain the exact create only until the first inbound frame.
			// Never replay a partial stream or a send with an unknown outcome.
			if retryPayload != nil {
				payload := retryPayload
				retryPayload = nil
				if !accepted && pendingControl == nil && sentControl == nil && len(state.controls) == 0 && c.Request.Context().Err() == nil && s.ctx.Err() == nil && s.canRenewWindow(incoming.body, create.StreamID) {
					finishWindowBilling = nil // RefreshWindowBilling releases the old reservation.
					refreshed, err := relaychannel.RefreshWindowBilling(c, info)
					if err != nil {
						return responsesWSWindowError(err)
					}
					finishWindowBilling = refreshed
					if info.WindowBilling == nil {
						return responsesWSWindowError(errors.New("missing refreshed window authorization"))
					}
					if apiErr = prepareRequestBilling(c, info, true); apiErr != nil {
						return apiErr
					}
					if c.Request.Context().Err() != nil || s.ctx.Err() != nil || len(state.controls) != 0 {
						return types.NewError(context.Canceled, types.ErrorCodeDoRequestFailed, types.ErrOptionWithSkipRetry())
					}
					info.RetryIndex++
					if writeErr := s.writeCreate(c, info, payload); writeErr != nil {
						state.closeAfter = true
						return writeErr
					}
					continue
				}
			}
			// Never expose an internal retry receipt to a client or plugin,
			// including a late or untrusted receipt that cannot trigger retry.
			if bytes.Contains(incoming.body, []byte(`"__newapi_window_retry"`)) {
				var raw map[string]json.RawMessage
				if common.Unmarshal(incoming.body, &raw) == nil && raw["__newapi_window_retry"] != nil {
					delete(raw, "__newapi_window_retry")
					incoming.body, _ = common.Marshal(raw)
				}
			}
			info.SetFirstResponseTime()
			var event struct {
				dto.ResponsesStreamResponse
				StreamID string `json:"stream_id"`
				Message  string `json:"message"`
				Code     string `json:"code"`
			}
			if err := common.Unmarshal(incoming.body, &event); err != nil {
				info.StreamStatus.RecordError("invalid upstream websocket event")
			} else {
				if event.Type == "response.interrupt.accepted" || event.Type == "response.interrupt.failed" {
					// Acknowledgements are controls, never usage or a terminal.
					if interrupted && event.ResponseID == createdID && (event.StreamID == "" || event.StreamID == create.StreamID) {
						if err := s.writeCallClient(state, incoming.kind, relaychannel.SanitizeCodexDispatchWebSocketMessage(c, incoming.body)); err != nil {
							s.shutdown()
						}
					}
					continue
				}
				if event.Type != "error" && event.StreamID != "" && event.StreamID != create.StreamID {
					if err := s.writeCallClient(state, incoming.kind, incoming.body); err != nil {
						s.shutdown()
					}
					continue
				}
				// A repeated terminal from the previous response must never finish
				// a subsequent request on this persistent connection.
				if s.lastResponseID != "" && (event.ResponseID == s.lastResponseID || event.Response != nil && event.Response.ID == s.lastResponseID) {
					continue
				}
				policyResult := relaychannel.ProcessNewAPIPolicyWebSocketMessage(c, incoming.body)
				policyTerminated = policyTerminated || policyResult.Terminate
				incoming.body = relaychannel.SanitizeCodexDispatchWebSocketMessage(c, incoming.body)
				if event.Type == "error" {
					var rejection responsesWSErrorEvent
					_ = common.Unmarshal(incoming.body, &rejection)
					if rejection.ResponseID != "" && rejection.ResponseID == s.lastResponseID {
						continue
					}
					terminal, ambiguous, controlError := responsesWSErrorEndsRequest(rejection, create.StreamID, responseID, sentControl)
					if !terminal {
						if err := s.writeCallClient(state, incoming.kind, incoming.body); err != nil {
							s.shutdown()
						}
						// Only a control error in this stream resolves its pending control.
						if controlError {
							sentControl = nil
						}
						continue
					}
					if accepted {

						accumulator.Observe(&event.ResponsesStreamResponse, incoming.body)
						info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
						s.lastResponseID = responseID
						state.closeAfter = ambiguous
						s.publishTerminal(state, info, incoming)
						ConsumeResponsesQuota(c, info, accumulator.Finish())
						return nil
					}
					if rejection.Error == nil {
						// An error frame without an error object still describes the
						// rejected request; keep the client-facing type stable.
						rejection.Error = &types.OpenAIError{Type: "invalid_request_error", Message: event.Message, Code: event.Code}
					}
					rejected := types.WithOpenAIError(*rejection.Error, rejection.Status, types.ErrOptionWithSkipRetry())
					if rejected.StatusCode < 400 || rejected.StatusCode > 599 {
						rejected.StatusCode = http.StatusBadRequest
					}
					return rejected
				}
				// Check the original signed carrier and reject stale frames first.
				// Realtime sockets use a different protocol and keep response.done.
				switch event.Type {
				case "response.done", "response.completed", "response.error":
					event.Type, incoming.body = helper.NormalizeResponsesWSTerminal(event.Type, incoming.body)
				}
				if !accumulator.Observe(&event.ResponsesStreamResponse, incoming.body) {
					continue
				}
				if strings.HasPrefix(event.Type, "response.") {
					if !accepted {
						// Like HTTP, bind the session only once upstream accepted the request.
						service.RecordChannelAffinity(c, s.lockedChannelID)
					}
					accepted = true
					if event.Response != nil && event.Response.ID != "" {
						responseID = event.Response.ID
					} else if event.ResponseID != "" {
						responseID = event.ResponseID
					}
					if event.Type == "response.created" {
						createdID = responseID
					}
				}
			}
			switch event.Type {
			case "response.completed", "response.done", "response.incomplete", "response.failed", "response.error", "response.cancelled", "response.canceled":
				s.lastResponseID = responseID
				info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
				if socket != nil {
					if body := socket.Terminal(incoming.body); body != nil {
						incoming.body = body
					}
					if stop := socket.Stopped(); stop != nil {
						body, err := buildResponsesWSErrorPayload(create.EventID, create.StreamID, stop)
						if err == nil {
							incoming.body = body
						}
					}
				}
				s.publishTerminal(state, info, incoming)
				ConsumeResponsesQuota(c, info, accumulator.Finish())
				return nil
			}
			if socket != nil && incoming.kind == websocket.TextMessage {
				socket.Event(incoming.body)
			} else if err := s.writeCallClient(state, incoming.kind, incoming.body); err != nil {
				s.shutdown()
			}
			if accepted && pendingControl != nil {
				if err := s.writeTarget(websocket.TextMessage, pendingControl); err != nil {
					s.shutdown()
				}
				sentControl = pendingControl
				pendingControl = nil
			}
			if socket != nil && socket.Stopped() != nil && !cancelSent && sentControl == nil {
				cancelSent = true
				cancel := map[string]string{"type": "response.cancel", "event_id": "evt_" + common.GetUUID()}
				if responseID != "" {
					cancel["response_id"] = responseID
				}
				if create.StreamID != "" {
					cancel["stream_id"] = create.StreamID
				}
				body, _ := common.Marshal(cancel)
				if err := s.writeTarget(websocket.TextMessage, body); err != nil {
					s.shutdown()
				}
				sentControl = body
			}
		case interrupt := <-state.interrupts:
			switch {
			case interrupt.ResponseID != createdID || (interrupt.StreamID != "" && interrupt.StreamID != create.StreamID):
				s.rejectInterrupt(interrupt, "response_not_active")
			case s.interruptUnsupported || interrupt.Mode != "discard_partial_items":
				s.rejectInterrupt(interrupt, "interrupt_not_supported")
			case interrupted || pendingControl != nil || sentControl != nil:
				s.rejectInterrupt(interrupt, "interrupt_already_pending")
			default:
				interrupt.StreamID = create.StreamID
				body, _ := common.Marshal(interrupt)
				if err := s.writeTarget(websocket.TextMessage, body); err != nil {
					s.shutdown()
				}
				interrupted = true
			}
		case control := <-state.controls:
			state.traffic.ClientIn.Add(int64(len(control.body)))
			if interrupted || pendingControl != nil || sentControl != nil {
				s.sendError(control.eventID, control.streamID, newResponsesWSInvalidRequestError(errors.New("a response control event is already pending")))
				continue
			}
			if !accepted {
				pendingControl = control.body
				continue
			}
			if err := s.writeTarget(websocket.TextMessage, control.body); err != nil {
				s.shutdown()
			}
			sentControl = control.body
		case <-idle.C:
			info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonTimeout, context.DeadlineExceeded)
			state.closeAfter = true
			state.closeReason = "stream_timeout"
			ConsumeResponsesQuota(c, info, accumulator.Finish())
			return nil
		case <-s.ctx.Done():
			info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonClientGone, s.ctx.Err())
			ConsumeResponsesQuota(c, info, accumulator.Finish())
			return nil
		}
	}
}

// A single generation is active, but a cancel can fail independently. Correlate
// available IDs first; uncorrelated control/server errors require a bounded
// connection close because continuing could leave the generation stuck forever.
func responsesWSErrorEndsRequest(event responsesWSErrorEvent, streamID, responseID string, control []byte) (terminal, ambiguous, controlError bool) {
	if len(control) > 0 {
		var pending struct {
			EventID    string `json:"event_id"`
			StreamID   string `json:"stream_id"`
			ResponseID string `json:"response_id"`
		}
		_ = common.Unmarshal(control, &pending)
		if event.EventID != "" && event.EventID == pending.EventID {
			return false, false, true
		}
		if event.ResponseID != "" && event.ResponseID == pending.ResponseID && event.ResponseID != responseID {
			return false, false, true
		}
		if (event.StreamID == "" || event.StreamID == pending.StreamID) && event.Error != nil && event.Error.Type == "invalid_request_error" {
			switch event.Error.Code {
			case "response_not_found", "response_not_active", "response_already_completed":
				return false, false, true
			}
		}
	}
	if event.StreamID != "" && event.StreamID != streamID || responseID != "" && event.ResponseID != "" && event.ResponseID != responseID {
		return false, false, false
	}
	return true, len(control) > 0 && event.ResponseID == "", false
}

func (s *responsesWSSession) restoreConnectionContext(c *gin.Context, model string) *types.NewAPIError {
	// The channel type is not rechecked: a locked channel keeps its type, and
	// the FilterResponsesWebSocket rules were applied when it was selected.
	channel, err := appmodel.CacheGetChannel(s.lockedChannelID)
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled || !channel.GetSetting().ResponsesWebSocketEnabled {
		return types.NewErrorWithStatusCode(errors.New("Responses WebSocket is disabled for this channel"), types.ErrorCode("responses_websocket_disabled"), http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	keyEnabled := channel.Key == s.lockedKey
	if channel.ChannelInfo.IsMultiKey {
		keys := channel.GetKeys()
		status := channel.ChannelInfo.MultiKeyStatusList[s.lockedKeyIndex]
		keyEnabled = s.lockedKeyIndex >= 0 && s.lockedKeyIndex < len(keys) && keys[s.lockedKeyIndex] == s.lockedKey && (status == 0 || status == common.ChannelStatusEnabled)
	}
	if !keyEnabled {
		return types.NewErrorWithStatusCode(errors.New("the upstream connection credential is no longer enabled"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	// Changes that alter the physical upstream connection require a new
	// handshake. Request-level settings can be refreshed without rotating keys.
	if channel.GetBaseURL() != s.lockedContext[appconstant.ContextKeyChannelBaseUrl] ||
		!reflect.DeepEqual(channel.GetHeaderOverride(), s.lockedContext[appconstant.ContextKeyChannelHeaderOverride]) {
		return types.NewErrorWithStatusCode(errors.New("upstream connection settings changed; reconnect required"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	if previous, ok := s.lockedContext[appconstant.ContextKeyChannelSetting].(dto.ChannelSettings); ok && previous.Proxy != channel.GetSetting().Proxy {
		return types.NewErrorWithStatusCode(errors.New("upstream proxy changed; reconnect required"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	// An advanced custom connection was dialed through the route matched for
	// this model. Only the fields that shape the upstream handshake force a
	// reconnect: target path, protocol conversion and credential placement.
	// Other channel types match the zero route on both sides.
	route, _ := channel.GetOtherSettings().AdvancedCustom.MatchPathForModel(c.Request.URL.Path, model)
	if strings.TrimSpace(route.UpstreamPath) != strings.TrimSpace(s.lockedRoute.UpstreamPath) ||
		route.Converter != s.lockedRoute.Converter ||
		!reflect.DeepEqual(route.Auth, s.lockedRoute.Auth) {
		return types.NewErrorWithStatusCode(errors.New("upstream route changed; reconnect required"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	if c.GetInt("channel_id") != s.lockedChannelID {
		return types.NewErrorWithStatusCode(errors.New("channel pin changed; reconnect required"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	group := common.GetContextKeyString(c, appconstant.ContextKeyUsingGroup)
	if group == "auto" {
		if !slices.Contains(service.GetRequestAutoGroups(c, common.GetContextKeyString(c, appconstant.ContextKeyUserGroup)), s.lockedGroup) {
			return types.NewErrorWithStatusCode(errors.New("the connection group is no longer allowed"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
		}
		group = s.lockedGroup
		common.SetContextKey(c, appconstant.ContextKeyAutoGroup, group)
	}
	if !middleware.ResponsesWSChannelAllowed(c, channel, group, model, s.lockedKey) {
		return types.NewErrorWithStatusCode(errors.New("the connection channel is no longer allowed for this group and model"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	for key, value := range s.lockedContext {
		c.Set(string(key), value)
	}
	common.SetContextKey(c, appconstant.ContextKeyChannelSetting, channel.GetSetting())
	common.SetContextKey(c, appconstant.ContextKeyChannelOtherSetting, channel.GetOtherSettings())
	common.SetContextKey(c, appconstant.ContextKeyChannelParamOverride, channel.GetParamOverride())
	common.SetContextKey(c, appconstant.ContextKeyChannelModelMapping, channel.GetModelMapping())
	common.SetContextKey(c, appconstant.ContextKeyChannelStatusCodeMapping, channel.GetStatusCodeMapping())
	return mediainput.Check(c)
}

func buildResponsesWSCreatePayload(c *gin.Context, info *relaycommon.RelayInfo, req dto.OpenAIResponsesRequest, generate json.RawMessage, streamID string) ([]byte, *types.NewAPIError) {
	info.CodexCacheCompaction = false
	_, body, closer, apiErr := PrepareResponsesRequest(c, info, &req)
	if apiErr != nil {
		return nil, apiErr
	}
	defer closer.Close()
	jsonData, err := io.ReadAll(body)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeReadRequestBodyFailed, types.ErrOptionWithSkipRetry())
	}
	event, err := buildResponsesWSCreateEvent(jsonData, generate, streamID)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	// A connection can carry both regular and compaction turns. Its initial
	// handshake headers never classify a later response.create.
	if relaychannel.IsCodex2APIPolicyDestination(info.ChannelBaseUrl, info.ApiKey) {
		info.CodexCacheCompaction = responsesWireCompaction(event)
	}
	return event, nil
}

func (s *responsesWSSession) startTargetReader(target *websocket.Conn) {
	limit := int64(helper.DefaultMaxScannerBufferSize)
	if appconstant.StreamScannerMaxBufferMB > 0 {
		limit = int64(appconstant.StreamScannerMaxBufferMB) << 20
	}
	if size := s.lease.Settings().UpstreamMessageMiB; size > 0 {
		limit = int64(size) << 20
	}
	target.SetReadLimit(limit)
	s.workers.Go(func() {
		for {
			kind, body, err := target.ReadMessage()
			incoming := responsesWSMessage{kind: kind, body: body, err: err}
			if state := s.getCurrent(); state != nil {
				select {
				case state.inbox <- incoming:
				case <-state.done:
					if err == nil {
						body = relaychannel.SanitizeCodexDispatchWebSocketMessage(nil, body)
						if writeErr := s.writeClient(kind, body); writeErr != nil {
							s.shutdown()
							return
						}
					} else {
						s.lease.Close("upstream_closed")
					}
				case <-s.ctx.Done():
					return
				}
			} else if err == nil {
				body = relaychannel.SanitizeCodexDispatchWebSocketMessage(nil, body)
				if writeErr := s.writeClient(kind, body); writeErr != nil {
					s.shutdown()
					return
				}
			} else {
				s.lease.Close("upstream_closed")
			}
			if err != nil {
				return
			}
		}
	})
}

func (s *responsesWSSession) getCurrent() *responsesWSCallState {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.current
}

func (s *responsesWSSession) tryReserveCurrent(state *responsesWSCallState) bool {
	s.stateMu.Lock()
	if current := s.current; current != nil && current.settling {
		// The client can send its next request immediately after seeing a
		// terminal. Admission waits for settlement and middleware release,
		// instead of rejecting that legitimate next turn or racing its quota.
		s.stateMu.Unlock()
		select {
		case <-current.done:
		case <-s.ctx.Done():
			return false
		}
		s.stateMu.Lock()
	}
	defer s.stateMu.Unlock()
	if s.current != nil || !s.lease.BeginTurn() {
		return false
	}
	s.current = state
	return true
}

func (s *responsesWSSession) publishTerminal(state *responsesWSCallState, info *relaycommon.RelayInfo, message responsesWSMessage) {
	s.stateMu.Lock()
	state.settling = true
	s.stateMu.Unlock()
	err := s.writeCallClient(state, message.kind, message.body)
	info.StreamStatus.RecordTerminalWrite(err)
	if err != nil {
		state.closeAfter = true
		info.StreamStatus.RecordError("failed to deliver terminal websocket event")
	}
}

func (s *responsesWSSession) getTarget() *websocket.Conn {
	s.connectionMu.Lock()
	defer s.connectionMu.Unlock()
	return s.target
}

func (s *responsesWSSession) setTarget(target *websocket.Conn) bool {
	s.connectionMu.Lock()
	defer s.connectionMu.Unlock()
	if s.ctx.Err() != nil {
		_ = target.Close()
		return false
	}
	s.target = target
	s.lease.FinishDial(true)
	return true
}

func (s *responsesWSSession) writeCreate(c *gin.Context, info *relaycommon.RelayInfo, payload []byte) *types.NewAPIError {
	frame, err := s.lockedPolicy.ReviewFrameWithInfo(c, payload, info)
	if errors.Is(err, relaychannel.ErrWSWindowReconnect) {
		return types.NewErrorWithStatusCode(err, "window_reconnect_required", http.StatusConflict, types.ErrOptionWithSkipRetry())
	}
	if err == nil {
		err = s.writeTarget(websocket.TextMessage, frame)
	}
	if err != nil {
		return types.NewError(err, types.ErrorCodeBadResponse, types.ErrOptionWithSkipRetry())
	}
	if flow := common.RequestTraffic(c); flow != nil {
		flow.CompressionSaved.Add(flow.PendingCompression.Swap(0))
	}
	return nil
}

func (s *responsesWSSession) writeTarget(kind int, message []byte) error {
	s.targetWriteMu.Lock()
	defer s.targetWriteMu.Unlock()
	target := s.getTarget()
	if target == nil {
		return errors.New("responses websocket upstream is not connected")
	}
	if err := target.SetWriteDeadline(time.Now().Add(s.writeTimeout)); err != nil {
		return err
	}
	if err := target.WriteMessage(kind, message); err != nil {
		return err
	}
	if state := s.getCurrent(); state != nil {
		state.traffic.UpstreamOut.Add(int64(len(message)))
	}
	return nil
}

func (s *responsesWSSession) writeCallClient(state *responsesWSCallState, kind int, message []byte) error {
	if err := s.writeClient(kind, message); err != nil {
		return err
	}
	state.traffic.ClientOut.Add(int64(len(message)))
	return nil
}

func (s *responsesWSSession) writeClient(kind int, message []byte) error {
	s.clientWriteMu.Lock()
	defer s.clientWriteMu.Unlock()
	if err := s.client.SetWriteDeadline(time.Now().Add(s.writeTimeout)); err != nil {
		return err
	}
	return s.client.WriteMessage(kind, message)
}

func (s *responsesWSSession) rejectInterrupt(control responsesWSInterrupt, code string) {
	event := gin.H{"type": "response.interrupt.failed", "response_id": control.ResponseID,
		"error": gin.H{"code": code, "message": "Cannot interrupt this response"}}
	if control.StreamID != "" {
		event["stream_id"] = control.StreamID
	}
	body, _ := common.Marshal(event)
	if s.writeClient(websocket.TextMessage, body) != nil {
		s.shutdown()
	}
}

func (s *responsesWSSession) sendError(eventID, streamID string, apiErr *types.NewAPIError) {
	if apiErr == nil {
		return
	}
	payload, err := buildResponsesWSErrorPayload(eventID, streamID, apiErr)
	if err == nil {
		if s.writeClient(websocket.TextMessage, payload) != nil {
			s.shutdown()
		}
	}
}

func (s *responsesWSSession) closeTarget() {
	s.connectionMu.Lock()
	target, unregister := s.target, s.unregister
	s.target, s.unregister = nil, nil
	s.connectionMu.Unlock()
	if unregister != nil {
		unregister()
	}
	if target != nil {
		_ = target.Close()
		s.lease.UpstreamClosed()
	}
}

func (s *responsesWSSession) shutdown() {
	s.lease.Close("transport_error")
}

func (s *responsesWSSession) closeSockets() {
	s.socketClose.Do(func() {
		switch s.lease.CloseReason() {
		case "shutdown", "idle_timeout", "first_frame_timeout":
			_ = s.client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, "connection closing"), time.Now().Add(time.Second))
		}
		s.closeTarget()
		_ = s.client.Close()
	})
}

func (s *responsesWSSession) registerChannelClose(channelID int) {
	unregister := wsmanager.Register(channelID, wsmanager.KindResponses, s.closeForPolicy)
	s.connectionMu.Lock()
	if s.ctx.Err() != nil {
		s.connectionMu.Unlock()
		unregister()
		return
	}
	s.unregister = unregister
	s.connectionMu.Unlock()
}

// closeForPolicy tells both peers why the connection ends, like the realtime
// relay does; WriteControl is safe alongside a blocked data writer.
func (s *responsesWSSession) closeForPolicy(reason string) {
	s.lease.NoteCloseReason("channel_revoked")
	closeMessage := websocket.FormatCloseMessage(websocket.ClosePolicyViolation, reason)
	deadline := time.Now().Add(time.Second)
	_ = s.client.WriteControl(websocket.CloseMessage, closeMessage, deadline)
	if target := s.getTarget(); target != nil {
		_ = target.WriteControl(websocket.CloseMessage, closeMessage, deadline)
	}
	s.lease.Close("channel_revoked")
}

// Stream identity belongs to the WebSocket envelope. For the legacy wrapped
// input, the top-level field takes precedence over response.stream_id.
func parseResponsesWSEnvelope(message []byte) (responsesWSCreateEvent, string, error) {
	var event responsesWSCreateEvent
	if err := common.Unmarshal(message, &event); err != nil {
		return event, "", fmt.Errorf("invalid websocket event json: %w", err)
	}
	streamRaw := event.StreamID
	if len(streamRaw) == 0 && len(event.Request) > 0 {
		var wrapped struct {
			StreamID json.RawMessage `json:"stream_id"`
		}
		if err := common.Unmarshal(event.Request, &wrapped); err == nil {
			streamRaw = wrapped.StreamID
		}
	}
	var streamID string
	if len(streamRaw) > 0 {
		if err := common.Unmarshal(streamRaw, &streamID); err != nil || len(streamID) < 1 || len(streamID) > 256 {
			return event, "", errors.New("stream_id must contain 1-256 ASCII letters, digits, underscores, hyphens, or periods")
		}
		for _, char := range streamID {
			if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-' || char == '.') {
				return event, "", errors.New("stream_id must contain only ASCII letters, digits, underscores, hyphens, or periods")
			}
		}
	}
	if strings.TrimSpace(event.Type) == "" {
		return event, streamID, errors.New("websocket event type is required")
	}
	return event, streamID, nil
}

func newResponsesWSInvalidRequestError(err error) *types.NewAPIError {
	return types.NewErrorWithStatusCode(err, types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
}

// normalizeResponsesWSCreateEvent builds the HTTP-shaped request body from a
// response.create whose envelope the read loop already parsed and validated.
// The message is decoded once more as a raw map (the body source) and once as
// the typed request; the envelope is not parsed again.
func normalizeResponsesWSCreateEvent(message []byte, event responsesWSCreateEvent, streamID string) (responsesWSCreateRequest, error) {
	create := responsesWSCreateRequest{StreamID: streamID, Generate: event.Generate}
	// Decode the wrapped request on its own so outer fields cannot enter the HTTP body.
	source := message
	if len(event.Request) > 0 {
		source = event.Request
	}
	var raw map[string]json.RawMessage
	if err := common.Unmarshal(source, &raw); err != nil {
		return create, err
	}
	if len(event.Request) > 0 {
		if len(create.Generate) == 0 {
			create.Generate = raw["generate"]
		}
	} else {
		for _, key := range []string{"type", "event_id", "background", "stream", "stream_options"} {
			delete(raw, key)
		}
	}
	switch string(create.Generate) {
	case "", "null":
		create.Generate = nil
	case "false", "true":
	default:
		return create, errors.New("generate must be a boolean")
	}
	delete(raw, "generate")
	delete(raw, "stream_id")
	raw["stream"] = json.RawMessage(`true`)
	payload, err := common.Marshal(raw)
	if err != nil {
		return create, err
	}
	if err := common.Unmarshal(payload, &create.Request); err != nil {
		return create, err
	}
	if helper.ExceedsMaxTokensLimit(create.Request.MaxOutputTokens) {
		return create, errors.New("max_output_tokens is invalid")
	}
	create.Request.Stream = common.GetPointer(true)
	create.Request.StreamOptions = nil
	create.Body = payload
	return create, nil
}

func buildResponsesWSCreateEvent(jsonData []byte, generate json.RawMessage, streamID string) ([]byte, error) {
	var event map[string]json.RawMessage
	if err := common.Unmarshal(jsonData, &event); err != nil {
		return nil, err
	}
	typeData, err := common.Marshal(responsesWSEventTypeResponseCreate)
	if err != nil {
		return nil, err
	}
	event["type"] = typeData
	// The normalized body never carries stream_id; a channel parameter
	// override may inject one, and it must not shadow the envelope's value.
	delete(event, "__newapi_review")
	delete(event, "__newapi_window_retry")
	delete(event, "__newapi_policy_event_id")
	delete(event, "stream_id")
	if streamID != "" {
		streamData, err := common.Marshal(streamID)
		if err != nil {
			return nil, err
		}
		event["stream_id"] = streamData
	}
	delete(event, "event_id")
	delete(event, "background")
	delete(event, "stream")
	delete(event, "stream_options")
	// Only the client envelope selects a non-generating operation. An HTTP
	// channel override must not turn a normal WS request into a prewarm.
	if len(generate) > 0 {
		event["generate"] = generate
	} else {
		delete(event, "generate")
	}
	return common.Marshal(event)
}

func buildResponsesWSErrorPayload(eventID, streamID string, apiErr *types.NewAPIError) ([]byte, error) {
	if apiErr == nil {
		return nil, errors.New("api error is nil")
	}
	status := apiErr.StatusCode
	if status == 0 {
		status = http.StatusInternalServerError
	}
	openaiErr := apiErr.ToOpenAIError()
	return common.Marshal(&responsesWSErrorEvent{
		Type:     "error",
		Status:   status,
		EventID:  eventID,
		StreamID: streamID,
		Error:    &openaiErr,
	})
}

// checkResponsesWSModelAccess applies the token model limit with the same name
// matching as the HTTP distributor. Unlike HTTP, it also runs for requests
// pinned to a channel: the check is stricter there on purpose, because a
// persistent connection keeps serving the model after the pin was resolved.
func checkResponsesWSModelAccess(c *gin.Context, modelName string) *types.NewAPIError {
	if !common.GetContextKeyBool(c, appconstant.ContextKeyTokenModelLimitEnabled) {
		return nil
	}
	raw, ok := common.GetContextKey(c, appconstant.ContextKeyTokenModelLimit)
	if !ok {
		return types.NewErrorWithStatusCode(errors.New("token has no model access"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	tokenModelLimit, ok := raw.(map[string]bool)
	if !ok {
		tokenModelLimit = map[string]bool{}
	}
	if _, allowed := tokenModelLimit[ratio_setting.FormatMatchingModelName(modelName)]; !allowed {
		return types.NewErrorWithStatusCode(fmt.Errorf("token is not allowed to use model %s", modelName), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	return nil
}

// selectResponsesWSChannel narrows the shared HTTP selection to channels that
// speak the Responses WebSocket protocol and renders its outcome as a
// non-retryable NewAPIError.
func selectResponsesWSChannel(c *gin.Context, modelName string, retryParam *service.RetryParam) (*appmodel.Channel, *types.NewAPIError) {
	var channel *appmodel.Channel
	var err error
	if retryParam.GetRetry() == 0 && len(retryParam.FullWSChannels) == 0 {
		channel, err = appmodel.CacheGetChannel(c.GetInt("channel_id"))
	} else {
		channel, _, err = service.CacheGetRandomSatisfiedChannel(retryParam)
		if err == nil && channel != nil {
			if apiErr := middleware.SetupContextForSelectedChannel(c, channel, modelName); apiErr != nil {
				return nil, apiErr
			}
		}
	}
	if err == nil && channel == nil && len(retryParam.FullWSChannels) > 0 {
		return nil, types.NewErrorWithStatusCode(wsmanager.ErrChannelLimit, types.ErrorCodeDoRequestFailed, http.StatusTooManyRequests, types.ErrOptionWithSkipRetry())
	}
	if err != nil || channel == nil {
		return nil, types.NewErrorWithStatusCode(errors.New("no available Responses WebSocket channel"), types.ErrorCodeGetChannelFailed, http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
	}
	setting := channel.GetSetting()
	if !setting.ResponsesWebSocketEnabled {
		return nil, types.NewErrorWithStatusCode(errors.New("Responses WebSocket is disabled for this channel"), types.ErrorCode("responses_websocket_disabled"), http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	common.SetContextKey(c, appconstant.ContextKeyChannelSetting, setting)
	if apiErr := mediainput.Check(c); apiErr != nil {
		return nil, apiErr
	}
	return channel, nil
}

func (s *responsesWSSession) canRenewWindow(body []byte, streamID string) bool {
	var event responsesWSErrorEvent
	return bytes.Contains(body, []byte(`"__newapi_window_retry"`)) && common.Unmarshal(body, &event) == nil &&
		event.Type == "error" && event.Status == http.StatusBadRequest && event.ResponseID == "" && event.StreamID == streamID &&
		event.Error != nil && event.Error.Code == "window_billing_refresh_required" && s.lockedPolicy.ConsumeWindowRetry(event.WindowRetry)
}

func prepareResponsesWSWindow(c *gin.Context, info *relaycommon.RelayInfo) (func(bool), *types.NewAPIError) {
	finish, err := relaychannel.PrepareWindowBilling(c, info)
	if err == nil {
		return finish, nil
	}
	return finish, responsesWSWindowError(err)
}

func responsesWSWindowError(err error) *types.NewAPIError {
	var denied *relaychannel.WindowAdmissionDenied
	if errors.As(err, &denied) {
		return types.NewErrorWithStatusCode(err, "session_creation_limit_exceeded", http.StatusBadRequest, types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
	}
	return types.NewErrorWithStatusCode(err, "window_service_unavailable", http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
}

// reloadResponsesWSCreate decodes a create body the request plugins' ingress
// changed, with the checks the first decode applied.
func reloadResponsesWSCreate(c *gin.Context, create *responsesWSCreateRequest) *types.NewAPIError {
	storage, err := common.GetBodyStorage(c)
	var body []byte
	if err == nil {
		body, err = storage.Bytes()
	}
	var request dto.OpenAIResponsesRequest
	if err == nil {
		err = common.Unmarshal(body, &request)
	}
	if err == nil && helper.ExceedsMaxTokensLimit(request.MaxOutputTokens) {
		err = errors.New("max_output_tokens is invalid")
	}
	if err != nil {
		return newResponsesWSInvalidRequestError(err)
	}
	if request.Model != create.Request.Model {
		return newResponsesWSInvalidRequestError(errors.New("a request plugin cannot change the selected model"))
	}
	request.Stream = nil
	request.StreamOptions = nil
	create.Request = request
	return nil
}
