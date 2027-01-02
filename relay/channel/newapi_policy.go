package channel

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	common2 "github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/imagewire"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	newAPISignatureVersion  = "1"
	newAPIPolicyMetaVersion = "policy-meta-v1"
)

var newAPIPolicyHeaderNames = []string{
	"X-NewAPI-Instance-ID",
	"X-NewAPI-User-ID",
	"X-NewAPI-Client-IP",
	"X-NewAPI-Request-ID",
	"X-NewAPI-Timestamp",
	"X-NewAPI-Method",
	"X-NewAPI-Path",
	"X-NewAPI-Body-SHA256",
	"X-NewAPI-Signature-Version",
	"X-NewAPI-Signature",
	"X-NewAPI-Policy-Meta",
	"X-NewAPI-Policy-Meta-Signature",
}

type newAPIPolicyBinding struct {
	PlatformID          string `json:"platform_id"`
	Target              string `json:"target"`
	CodexKeyFingerprint string `json:"codex_key_fingerprint"`
	Secret              string `json:"secret"`
	Enabled             bool   `json:"enabled"`
	Profile             string `json:"profile,omitempty"`
	Mode                string `json:"mode,omitempty"`
}

type newAPIPolicyConfig struct {
	Enabled     bool
	Bindings    []newAPIPolicyBinding
	Enforcement newAPIPolicyEnforcementConfig
}

type newAPIPolicyEnforcementConfig struct {
	AuditEnabled       bool
	StrikeEnabled      bool
	AccountBanEnabled  bool
	DeviceBlockEnabled bool
	BanAfter           int
	WindowSeconds      int
}

type newAPIPolicyRequestContext struct {
	images           *imagewire.Plan
	delivery         *swDeliveryAttempt
	ErrorAttempt     *common2.CodexUpstreamErrorAttempt
	DispatchAttempt  *common2.CodexDispatchAttempt
	RequestID        string
	LogRequestID     string
	SearchBodyDigest string
	UserID           int
	ClientIP         string
	InstallationID   string
	PlatformID       string
	ChannelID        int
	Secret           string
	Enforcement      newAPIPolicyEnforcementConfig
}

// NewAPIPolicyConnection keeps the verified handshake binding for a persistent
// WebSocket. Attempt recorders are renewed for every authenticated client call.
type NewAPIPolicyConnection struct {
	request          newAPIPolicyRequestContext
	reviewFrames     bool
	signedRounds     bool
	windowRounds     bool
	windowScope      string
	handshakeGrantID string
	windowProof      string
	nextTurn         int64
}

func CaptureNewAPIPolicyConnection(c *gin.Context) *NewAPIPolicyConnection {
	if c == nil {
		return nil
	}
	value, _ := c.Get(newAPIPolicyRequestContextGinKey)
	request, ok := value.(newAPIPolicyRequestContext)
	if !ok || request.Secret == "" {
		return nil
	}
	request.ErrorAttempt, request.DispatchAttempt = nil, nil
	return &NewAPIPolicyConnection{
		request:          request,
		reviewFrames:     c.GetBool("codex_review_frames"),
		signedRounds:     c.GetBool("codex_signed_rounds"),
		windowRounds:     c.GetBool("codex_window_rounds"),
		windowScope:      c.GetString("window_billing_scope"),
		handshakeGrantID: c.GetString("codex_handshake_grant_id"),
	}
}

var ErrWSWindowReconnect = errors.New("websocket window authorization changed, reconnect required")

// ReviewFrame signs the exact outgoing create against this handshake and turn.
func (connection *NewAPIPolicyConnection) ReviewFrame(c *gin.Context, body []byte) ([]byte, error) {
	return connection.ReviewFrameWithInfo(c, body, nil)
}

// ReviewFrameWithInfo binds the local per-request log ID to this exact
// create. Preserve the original handshake identity for policy responses.
func (connection *NewAPIPolicyConnection) ReviewFrameWithInfo(c *gin.Context, body []byte, info *relaycommon.RelayInfo) ([]byte, error) {
	if connection == nil {
		return body, nil
	}
	connection.windowProof = ""
	if !connection.windowRounds {
		// Older peers only see the grant sent during the upgrade. Do not
		// dispatch under that grant when this turn has a different one.
		id := ""
		if info != nil && info.WindowBilling != nil {
			id = info.WindowBilling.ID
		}
		if id != connection.handshakeGrantID {
			return nil, ErrWSWindowReconnect
		}
	}
	if !connection.reviewFrames {
		return body, nil
	}
	enabled := common2.GetContextKeyBool(c, constant.ContextKeyCYBCodexReview)
	link := relaycommon.ResponsesRoundLink{Handshake: connection.request.RequestID, Request: c.GetString(common2.RequestIdKey), Turn: connection.nextTurn + 1, Attempt: 1, Link: "signed_handshake"}
	if info != nil && info.RetryIndex > 0 {
		link.Attempt += info.RetryIndex
	}
	fields := map[string]any{"enabled": enabled}
	digest := sha256.Sum256(body)
	var canonical string
	if connection.signedRounds {
		if link.Request == "" || len(link.Request) > 64 || strings.ContainsAny(link.Request, "\r\n") || link.Attempt > 1_000_000 || link.Attempt < 1 {
			return nil, fmt.Errorf("invalid websocket request metadata")
		}
		link.Link = "signed_round"
		fields["request_id"], fields["attempt"] = link.Request, link.Attempt
		if connection.windowRounds {
			if info == nil || info.ChannelMeta == nil ||
				connection.windowScope == "" || connection.windowScope != c.GetString("window_billing_scope") ||
				connection.request.UserID != info.UserId || connection.request.ChannelID != info.ChannelId {
				return nil, ErrWSWindowReconnect
			}
			ticket := ""
			if info.WindowBilling != nil {
				ticket = info.WindowBilling.Ticket
				if len(ticket) == 0 || len(ticket) > 4096 || strings.ContainsAny(ticket, "\r\n") {
					return nil, fmt.Errorf("invalid websocket window authorization")
				}
			} else if !c.GetBool("responses_websocket_prewarm") || gjson.GetBytes(body, "generate").Type != gjson.False {
				return nil, ErrWSWindowReconnect
			}
			fields["window_grant"] = ticket
			canonical = fmt.Sprintf("review-frame-v3\n%s\n%d\n%t\n%s\n%d\n%x\n%x", link.Handshake, connection.nextTurn, enabled, link.Request, link.Attempt, sha256.Sum256([]byte(ticket)), digest)
		} else {
			canonical = fmt.Sprintf("review-frame-v2\n%s\n%d\n%t\n%s\n%d\n%x", link.Handshake, connection.nextTurn, enabled, link.Request, link.Attempt, digest)
		}
	} else {
		canonical = fmt.Sprintf("review-frame-v1\n%s\n%d\n%t\n%x", link.Handshake, connection.nextTurn, enabled, digest)
	}
	signature := newAPIHMAC(connection.request.Secret, canonical)
	fields["signature"] = signature
	result, err := sjson.SetBytes(body, "__newapi_review", fields)
	if err == nil {
		if connection.windowRounds {
			connection.windowProof = newAPIHMAC(connection.request.Secret, "window-retry-v1\n"+signature)
		}
		connection.nextTurn++
		if info != nil {
			info.ResponsesRound = &link
		}
	}
	return result, err
}

// Only the current signed create may be retried, and only on a verified
// pre-dispatch refusal. A provider error with the same code is insufficient.
func (connection *NewAPIPolicyConnection) ConsumeWindowRetry(proof string) bool {
	if connection == nil || connection.windowProof == "" || !hmac.Equal([]byte(connection.windowProof), []byte(proof)) {
		return false
	}
	connection.windowProof = ""
	return true
}

func (connection *NewAPIPolicyConnection) Bind(c *gin.Context) {
	if connection == nil || c == nil {
		return
	}
	c.Set(newAPIPolicyRequestContextGinKey, nil)
	request := connection.request
	request.InstallationID = c.GetString(common2.CodexPolicyDeviceContextKey)
	if c.GetInt("id") != request.UserID || c.GetInt("channel_id") != request.ChannelID {
		return
	}
	request.LogRequestID = c.GetString(common2.RequestIdKey)
	request.ErrorAttempt = common2.CodexUpstreamErrorAttemptForContext(c)
	request.DispatchAttempt = common2.CodexDispatchAttemptForContext(c)
	c.Set(newAPIPolicyRequestContextGinKey, request)
}

type newAPIPolicyRequestContextKey struct{}

const newAPIPolicyRequestContextGinKey = "newapi_codex2api_policy_request_context"

type newAPIPolicyMeta struct {
	// Bounded diagnostics for control requests only. These fields are
	// never used to choose an owner, exempt an operation or authorize it.
	ForkSource string `json:"fork_source,omitempty"`
	ForkGraph  string `json:"fork_graph,omitempty"`

	// A coherent user side chat in the original Responses graph. This
	// signed hint cannot itself authorize dispatch or change the tariff.
	UserSideChat bool `json:"user_side_chat,omitempty"`
	// The server-selected channel pool is independent of the downstream key's
	// own groups. Only the signed policy envelope may carry this decision.
	UARouted               bool   `json:"ua_routed,omitempty"`
	CYBReview              bool   `json:"cyb_review"`
	ReviewFrames           bool   `json:"review_frames,omitempty"`
	WindowRounds           bool   `json:"window_rounds,omitempty"`
	SignedRounds           bool   `json:"signed_rounds,omitempty"`
	SearchObservation      bool   `json:"search_observation,omitempty"`
	SWReceipt              string `json:"sw_receipt,omitempty"`
	IndependentRootVersion int    `json:"independent_root_version,omitempty"`
	// Policy ancestry is signed only for lock enforcement, never account routing.
	PolicyParentSessionID string `json:"policy_parent_session_id,omitempty"`
	// Only the authenticated user's server-side role may enable this signed
	// exemption. It preserves source addresses in model output, not credentials.
	PreserveUpstreamSource bool `json:"preserve_upstream_source,omitempty"`

	WindowGrant      string `json:"window_grant,omitempty"`
	PlatformID       string `json:"platform_id"`
	InstanceID       string `json:"instance_id,omitempty"`
	UserName         string `json:"user_name,omitempty"`
	UserEmail        string `json:"user_email,omitempty"`
	UserGroup        string `json:"user_group,omitempty"`
	Profile          string `json:"profile"`
	Mode             string `json:"mode"`
	Provider         string `json:"provider"`
	Protocol         string `json:"protocol"`
	OriginalEndpoint string `json:"original_endpoint,omitempty"`
	OriginalProtocol string `json:"original_protocol,omitempty"`
	RequestedModel   string `json:"requested_model,omitempty"`
	UpstreamModel    string `json:"upstream_model,omitempty"`
	ChannelID        int    `json:"channel_id,omitempty"`
	// TokenID and InstallationID are trusted, signed routing hints. They let
	// Codex2API narrow a no-root request to the same NewAPI user/token/device
	// without changing the canonical root-session fingerprint.
	TokenID            int    `json:"token_id,omitempty"`
	InstallationID     string `json:"installation_id,omitempty"`
	SessionFingerprint string `json:"session_fingerprint,omitempty"`
	RootSessionVersion int    `json:"root_session_version,omitempty"`
	RootSessionState   string `json:"root_session_state,omitempty"`
	// RootSessionRelation is derived from the validated native Codex graph. It
	// is never inferred from thread_source alone, so a client cannot exempt an
	// ordinary request merely by inventing a future source label.
	RootSessionRelation string `json:"root_session_relation,omitempty"`
	// ChatThreadID preserves the exact leaf when a Chat conversion drops
	// client_metadata. It is accepted only within the signed policy.
	ChatThreadID string `json:"chat_thread_id,omitempty"`
	// A signed description of an unlinked memory worker, never a parent
	// binding or a window exemption. Older gateways still see a conflict.
	MemoryThreadProof string `json:"memory_thread_proof,omitempty"`
	ThreadSource      string `json:"thread_source,omitempty"`
	RequestKind       string `json:"request_kind,omitempty"`
	SubagentKind      string `json:"subagent_kind,omitempty"`
	// SessionAccounting is a signed, gateway-derived instruction for
	// operational session/window accounting. Clients cannot activate it with a
	// bare header because Codex2API accepts it only inside verified policy meta.
	SessionAccounting string `json:"session_accounting,omitempty"`
	PassiveFeature    string `json:"passive_feature,omitempty"`
	// RootSessionFingerprint identifies the user-visible root conversation.
	// Unlike the legacy SessionFingerprint it is not derived from a binding
	// secret, so the same platform/user/session keeps one identity when traffic
	// moves between bindings. The enclosing policy metadata signature protects
	// this value from tampering.
	RootSessionFingerprint string `json:"root_session_fingerprint,omitempty"`
	RootSessionID          string `json:"root_session_id,omitempty"`
	// ForkedFromSessionFingerprint is a signed account-affinity hint. It lets
	// Codex2API prefer the source account without merging the fork's root/window.
	ForkedFromSessionFingerprint string `json:"forked_from_session_fingerprint,omitempty"`
	RootAccountWaitMillis        *int64 `json:"root_account_wait_millis,omitempty"`
	OriginalRootFingerprint      string `json:"original_root_fingerprint,omitempty"`
	RootAssociation              string `json:"root_association,omitempty"`
	RootCandidateCount           *int   `json:"root_candidate_count,omitempty"`
}

func applyNewAPIPolicyHeaders(c *gin.Context, req *http.Request, info *relaycommon.RelayInfo, requestBody io.Reader) error {
	common2.ClearResponsesUsageReview(c)
	if req == nil {
		return nil
	}
	// Clear an earlier attempt even if resolving this attempt's trusted
	// settings fails. No stale policy context or forwarded signature survives.
	if c != nil {
		c.Set(newAPIPolicyRequestContextGinKey, nil)
	}
	for _, name := range newAPIPolicyHeaderNames {
		req.Header.Del(name)
	}
	connection, err := authorizedWindowConnection(c, info)
	if err != nil {
		return err
	}
	var cfg newAPIPolicyConfig
	if connection != nil {
		cfg = connection.policy()
	} else {
		cfg, err = loadNewAPIPolicyConfig()
		if err != nil {
			return err
		}
	}
	return applyNewAPIPolicyHeadersWithConfig(c, req, info, requestBody, cfg)
}

func applyNewAPIPolicyHeadersWithConfig(c *gin.Context, req *http.Request, info *relaycommon.RelayInfo, requestBody io.Reader, cfg newAPIPolicyConfig) error {
	common2.ClearResponsesUsageReview(c)
	if req == nil {
		return nil
	}
	if c != nil {
		c.Set(newAPIPolicyRequestContextGinKey, nil)
	}
	for _, name := range newAPIPolicyHeaderNames {
		req.Header.Del(name)
	}

	proof, confirmed := confirmedChatThread(c)
	if !cfg.Enabled || c == nil || info == nil || info.ChannelMeta == nil {
		if confirmed {
			return fmt.Errorf("chat thread requires signed policy forwarding")
		}
		if info != nil && info.WindowBilling != nil {
			return fmt.Errorf("window billing requires signed policy forwarding")
		}
		return nil
	}
	binding, found := matchNewAPIPolicyBinding(cfg.Bindings, req.URL, info.ApiKey)
	if confirmed && (!found || info.UserId != proof.turn.UserID || info.TokenId != proof.turn.TokenID ||
		info.OriginModelName != proof.turn.Model || info.ChannelId != proof.binding.ChannelID ||
		c.Request.UserAgent() != proof.turn.UserAgent ||
		fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSpace(info.ApiKey)))) != proof.binding.KeyFingerprint) {
		return fmt.Errorf("chat thread authorization changed before dispatch")
	}
	if !found {
		if info.WindowBilling != nil {
			return fmt.Errorf("window billing requires the original signed destination")
		}
		return nil
	}

	bodyDigest, err := requestBodySHA256(req, requestBody)
	if err != nil {
		return fmt.Errorf("hash upstream request body: %w", err)
	}
	if info.UserId <= 0 {
		return fmt.Errorf("signed Codex2API policy request requires a positive user id")
	}
	clientIP := strings.TrimSpace(c.ClientIP())
	if clientIP == "" {
		return fmt.Errorf("signed Codex2API policy request requires a client ip")
	}
	requestID := strings.TrimSpace(info.RequestId)
	if requestID == "" {
		requestID = strings.TrimSpace(c.GetString(common2.RequestIdKey))
	}
	if requestID == "" {
		requestID = common2.NewRequestId()
	}
	if retryID := c.GetString("window_billing_retry_request_id"); retryID != "" && !strings.HasSuffix(req.URL.Path, "/session-windows") {
		requestID = retryID
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	userID := strconv.Itoa(info.UserId)
	canonical := strings.Join([]string{
		"v1", timestamp, requestID, userID, clientIP, method, path, bodyDigest,
	}, "\n")

	meta := newAPIPolicyMeta{
		UARouted:          info.ChannelId > 0 && common2.GetContextKeyBool(c, constant.ContextKeyChannelAffinityUserAgentRouted),
		ReviewFrames:      method == http.MethodGet && c.GetBool("responses_websocket"),
		SignedRounds:      method == http.MethodGet && c.GetBool("responses_websocket"),
		SearchObservation: method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/alpha/search"),
		CYBReview:         common2.GetContextKeyBool(c, constant.ContextKeyCYBCodexReview),
		PreserveUpstreamSource: common2.GetContextKeyInt(c, constant.ContextKeyUserId) == info.UserId &&
			common2.GetContextKeyInt(c, constant.ContextKeyUserStatus) == common2.UserStatusEnabled &&
			common2.GetContextKeyInt(c, constant.ContextKeyUserRole) >= common2.RoleAdminUser,
		PlatformID:         binding.PlatformID,
		InstanceID:         common2.GatewayInstanceID(),
		UserName:           common2.GetContextKeyString(c, constant.ContextKeyUserName),
		UserEmail:          info.UserEmail,
		UserGroup:          info.UserGroup,
		Profile:            binding.Profile,
		Mode:               binding.Mode,
		Provider:           "codex2api",
		Protocol:           string(info.GetFinalRequestRelayFormat()),
		OriginalEndpoint:   originalNewAPIRequestPath(c),
		OriginalProtocol:   string(info.RelayFormat),
		RequestedModel:     info.OriginModelName,
		UpstreamModel:      info.UpstreamModelName,
		ChannelID:          info.ChannelId,
		TokenID:            info.TokenId,
		InstallationID:     newAPIPolicyInstallationID(c, info),
		RootSessionVersion: 1,
	}
	meta.RootAccountWaitMillis = codexRootAccountWaitMillis(c)
	meta.IndependentRootVersion = independentCodexRootVersion(c)
	meta.PolicyParentSessionID = c.GetString(independentCodexPolicyParentKey)
	if association := CodexRequestRootAssociation(c); association.OriginalRootID != "" {
		meta.OriginalRootFingerprint = newAPIPolicyRootSessionFingerprint(binding.PlatformID, userID, association.OriginalRootID)
		meta.RootAssociation = association.Basis
		meta.RootCandidateCount = &association.Candidates
	}
	sessionID := newAPIPolicyStableSessionID(c, info)
	if sessionID != "" {
		meta.SessionFingerprint = newAPIPolicySessionFingerprint(binding.Secret, binding.PlatformID, userID, sessionID)
	}
	native := analyzeNewAPIPolicyRootSession(c, info, sessionID)
	rootSession := applyCodexPassiveRootSessionOverride(c, native)
	if native.harnessSession != "" && method == http.MethodPost && path == "/v1/responses" && native == rootSession {
		if err := forwardHarnessAffinity(req.Header, native.harnessSession); err != nil {
			return err
		}
	}
	if confirmed && (!native.confirmedChatThread || native != rootSession || meta.RootAssociation != "") {
		return fmt.Errorf("chat thread identity changed before dispatch")
	}
	if rootSession.independentRoot {
		meta.IndependentRootVersion = 1
		meta.PolicyParentSessionID = rootSession.policyParentID
		meta.SessionFingerprint = newAPIPolicySessionFingerprint(binding.Secret, binding.PlatformID, userID, rootSession.rootID)
	}
	if native == rootSession && method == http.MethodPost && (path == "/v1/responses" || path == "/v1/chat/completions") {
		forwardCodexConversationAlias(c.Request.Header, req.Header, native)
	}
	meta.RootSessionState = rootSession.state
	meta.RootSessionRelation = rootSession.relation
	meta.ThreadSource = rootSession.threadSource
	meta.RequestKind = rootSession.requestKind
	meta.SubagentKind = rootSession.subagentKind
	if rootSession.state == newAPIPolicyRootSessionResolved {
		meta.RootSessionID = rootSession.rootID
		meta.RootSessionFingerprint = newAPIPolicyRootSessionFingerprint(binding.PlatformID, userID, rootSession.rootID)
		if isChatCompletionIngress(c) && method == http.MethodPost && path == "/v1/chat/completions" &&
			native == rootSession && meta.IndependentRootVersion == 0 && meta.RootSessionRelation == newAPIPolicyRootSessionRelationRelated &&
			meta.TokenID > 0 && meta.ChannelID > 0 && meta.RootAssociation == "" && native.threadID != native.rootID &&
			validNewAPIPolicyRootSessionUUID(native.threadID) && validNewAPIPolicyRootSessionUUID(native.rootID) {
			switch {
			case native.confirmedChatThread:
				meta.ChatThreadID, meta.RootAssociation = native.threadID, "chat_confirmed_root"
			case len(chatClientMetadata(c).raw) > 0:
				meta.ChatThreadID, meta.RootAssociation = native.threadID, "chat_client_metadata"
			}
		}
		if strings.EqualFold(strings.TrimSpace(rootSession.threadSource), "user") && strings.TrimSpace(rootSession.subagentKind) == "" {
			meta.ForkedFromSessionFingerprint = newAPIPolicyRootSessionFingerprint(binding.PlatformID, userID, rootSession.forkedFromID)
		}
	}
	meta.PassiveFeature = codexPassiveRootSessionOverrideFeature(c)
	if err := ValidateWindowBillingDestination(info, binding, meta.RootSessionFingerprint); err != nil {
		return err
	}
	if info.WindowBilling != nil {
		meta.WindowGrant = info.WindowBilling.Ticket
		meta.WindowRounds = meta.SignedRounds
	} else if meta.SignedRounds && c.GetBool("responses_websocket_prewarm") && c.GetBool("codex_window_rounds") {
		// Negotiate per-frame authorization now. The next generating frame
		// on this socket will carry its own real ticket.
		meta.RequestKind = "prewarm"
		meta.WindowRounds = true
	}
	rootResolution := CodexRootSessionResolution{
		RootID:       rootSession.rootID,
		Resolved:     rootSession.state == newAPIPolicyRootSessionResolved,
		Related:      rootSession.relation == newAPIPolicyRootSessionRelationRelated,
		ThreadSource: rootSession.threadSource,
		RequestKind:  rootSession.requestKind,
		SubagentKind: rootSession.subagentKind,
	}
	if feature, ok := ClassifyCodexSessionAccountingBypass(rootResolution); ok {
		meta.SessionAccounting = "bypass"
		meta.PassiveFeature = feature
	}
	if meta.ForkedFromSessionFingerprint != "" && strings.HasSuffix(path, "/v1/session-windows") {
		switch native.threadSource {
		case "user", "tui_side_chat", "thread_sample":
			meta.ForkSource = native.threadSource
		default:
			meta.ForkSource = "other"
		}
		meta.ForkGraph = native.forkGraph
	}
	meta.UserSideChat = native.userSideChat && method == http.MethodPost && meta.OriginalEndpoint == "/v1/responses" &&
		(strings.HasSuffix(path, "/v1/session-windows") || strings.HasSuffix(path, "/v1/responses")) &&
		native.rootID == rootSession.rootID && meta.ThreadSource == "user" && meta.RequestKind == "turn" &&
		meta.RootSessionRelation == newAPIPolicyRootSessionRelationRelated && meta.ForkedFromSessionFingerprint != "" &&
		meta.PassiveFeature == "" && meta.SubagentKind == "" && meta.SessionAccounting == "" && !meta.UARouted &&
		meta.RootAssociation == "" && !c.GetBool(common2.CodexProtocolCompactionKey)
	if meta.ThreadSource == "memory_consolidation" && meta.RequestKind == "turn" && native == rootSession &&
		method == http.MethodPost && path == "/v1/chat/completions" && isChatCompletionIngress(c) {
		prepareChatMemoryIdentity(c, req.Header, info, native, &meta)
	}
	delivery, err := prepareSWDelivery(c, req, info, binding, native, meta, bodyDigest)
	if err != nil {
		return err
	}
	if delivery != nil && delivery.claim != nil {
		meta.SWReceipt = delivery.claim.ticket
	}
	metaJSON, err := common2.Marshal(meta)
	if err != nil {
		return fmt.Errorf("marshal Codex2API policy metadata: %w", err)
	}
	encodedMeta := base64.RawURLEncoding.EncodeToString(metaJSON)
	metaCanonical := strings.Join([]string{newAPIPolicyMetaVersion, requestID, bodyDigest, encodedMeta}, "\n")

	req.Header.Set("X-NewAPI-User-ID", userID)
	req.Header.Set("X-NewAPI-Client-IP", clientIP)
	req.Header.Set("X-NewAPI-Request-ID", requestID)
	req.Header.Set("X-NewAPI-Timestamp", timestamp)
	req.Header.Set("X-NewAPI-Method", method)
	req.Header.Set("X-NewAPI-Path", path)
	req.Header.Set("X-NewAPI-Body-SHA256", bodyDigest)
	req.Header.Set("X-NewAPI-Signature-Version", newAPISignatureVersion)
	req.Header.Set("X-NewAPI-Signature", newAPIHMAC(binding.Secret, canonical))
	req.Header.Set("X-NewAPI-Policy-Meta", encodedMeta)
	req.Header.Set("X-NewAPI-Policy-Meta-Signature", newAPIHMAC(binding.Secret, metaCanonical))
	searchDigest := ""
	if meta.SearchObservation {
		searchDigest = bodyDigest
	}
	requestContext := newAPIPolicyRequestContext{
		images:           signedRelayImages(c, req, requestBody, info.UserId, meta, bodyDigest, native),
		delivery:         delivery,
		SearchBodyDigest: searchDigest,
		ErrorAttempt:     common2.CodexUpstreamErrorAttemptForContext(c),
		DispatchAttempt:  common2.CodexDispatchAttemptForContext(c),
		RequestID:        requestID, UserID: info.UserId, ClientIP: clientIP, InstallationID: c.GetString(common2.CodexPolicyDeviceContextKey),
		PlatformID: binding.PlatformID, ChannelID: info.ChannelId, Secret: binding.Secret,
		Enforcement: cfg.Enforcement,
	}
	*req = *req.WithContext(context.WithValue(req.Context(), newAPIPolicyRequestContextKey{}, requestContext))
	c.Set(newAPIPolicyRequestContextGinKey, requestContext)
	if method == http.MethodPost && info.IsStream && strings.HasSuffix(path, "/responses") {
		common2.BindResponsesUsageReview(c, meta.PlatformID, meta.InstanceID, info.UserId, info.ChannelId, requestID)
	}
	return nil
}

// A legacy conversation header can establish the signed root while the
// ordinary forwarding list omits it. Canonicalize only on the bound Codex2
// hop and never let an alias overwrite a native graph or a channel override.
func forwardCodexConversationAlias(in, out http.Header, root newAPIPolicyRootSessionResolution) {
	if root.state != newAPIPolicyRootSessionResolved || root.relation != newAPIPolicyRootSessionRelationRoot ||
		root.turnLineageConflict || root.independentRoot || root.subagentKind != "" ||
		root.threadID != "" && root.threadID != root.rootID || len(in.Values("Session-Id")) != 0 || len(out.Values("Session-Id")) != 0 {
		return
	}
	var value string
	for _, key := range []string{"Session_id", "Conversation-Id", "Conversation_id", "X-NewAPI-Conversation-ID"} {
		values := in.Values(key)
		if len(values) == 0 {
			continue
		}
		if len(values) != 1 || value != "" || strings.TrimSpace(values[0]) != root.rootID {
			return
		}
		value = root.rootID
	}
	if value == "" || !validNewAPIPolicyRootSessionUUID(value) {
		return
	}
	for _, h := range []http.Header{in, out} {
		for _, key := range []string{"Thread-Id", "X-Session-ID", "OpenAI-Session-ID", "Session_id", "Conversation-Id", "Conversation_id", "X-NewAPI-Conversation-ID"} {
			if v := h.Values(key); len(v) > 1 || len(v) == 1 && strings.TrimSpace(v[0]) != value {
				return
			}
		}
	}
	// A complete turn envelope is already forwarded intact.
	if len(in.Values("X-Codex-Turn-Metadata")) == 1 && root.threadID == root.rootID && in.Get("Thread-Id") == "" {
		return
	}
	out.Set("Session-Id", value)
}

// newAPIPolicyStableSessionID intentionally accepts only explicit, stable
// conversation identifiers. previous_response_id is excluded because it
// changes on every turn and would let a locked conversation escape the lock.
// Content-derived guesses are also excluded to avoid merging unrelated chats
// that happen to start with the same prompt.
func newAPIPolicyStableSessionID(c *gin.Context, info *relaycommon.RelayInfo) string {
	if c != nil && c.Request != nil {
		for _, name := range []string{
			"X-NewAPI-Conversation-ID",
			"Conversation-Id", "Conversation_id",
			"Session-Id", "Session_id",
			"X-Session-ID", "OpenAI-Session-ID",
		} {
			if value := normalizeNewAPIPolicySessionID(c.GetHeader(name)); value != "" {
				return value
			}
		}
	}
	if info == nil {
		return ""
	}
	switch request := info.Request.(type) {
	case *dto.OpenAIResponsesRequest:
		if request == nil {
			return ""
		}
		if value := rawNewAPIPolicyJSONString(request.PromptCacheKey); value != "" {
			return value
		}
		return rawNewAPIPolicyConversationID(request.Conversation)
	case *dto.OpenAIResponsesCompactionRequest:
		if request == nil {
			return ""
		}
		return rawNewAPIPolicyJSONString(request.PromptCacheKey)
	case *dto.GeneralOpenAIRequest:
		if request == nil {
			return ""
		}
		if value := normalizeNewAPIPolicySessionID(request.PromptCacheKey); value != "" {
			return value
		}
		return rawNewAPIPolicyMetadataSessionID(request.Metadata)
	default:
		return ""
	}
}

// newAPIPolicyInstallationID extracts the device/install identifier from the
// original Codex request. It is included in signed policy metadata, so
// Codex2API can use it only as a bounded fallback scope; it never changes the
// canonical root-session fingerprint. The header is checked first for clients
// that send it separately, followed by client_metadata and embedded turn
// metadata used by Responses WS.
func newAPIPolicyInstallationID(c *gin.Context, info *relaycommon.RelayInfo) string {
	if c != nil {
		// Authentication captured the original UUID before request plugins or
		// channel overrides ran. Use the same value for signing and enforcement.
		if id := c.GetString(common2.CodexPolicyDeviceContextKey); id != "" {
			return id
		}
	}
	for _, name := range []string{"X-Codex-Installation-Id", "X-Codex-Installation-ID"} {
		if c != nil {
			if value := normalizeNewAPIPolicyInstallationID(c.GetHeader(name)); value != "" {
				return value
			}
		}
		if info != nil {
			for header, value := range info.RequestHeaders {
				if strings.EqualFold(strings.TrimSpace(header), name) {
					if normalized := normalizeNewAPIPolicyInstallationID(value); normalized != "" {
						return normalized
					}
				}
			}
		}
	}
	if value := findNewAPIPolicyInstallationID(chatClientMetadata(c).raw, 0); value != "" {
		return value
	}
	if raw := newAPIPolicyClientMetadata(info); len(raw) > 0 {
		if value := findNewAPIPolicyInstallationID(raw, 0); value != "" {
			return value
		}
	}
	if c != nil && c.Request != nil {
		for _, raw := range c.Request.Header.Values("X-Codex-Turn-Metadata") {
			if value := findNewAPIPolicyInstallationID([]byte(raw), 0); value != "" {
				return value
			}
		}
	}
	return ""
}

// CodexInstallationIDFromRequest extracts the native device/install marker
// from an inbound Codex request. It is intentionally a best-effort hint; the
// NewAPI policy metadata remains the authenticated source when traffic reaches
// Codex2API.
func CodexInstallationIDFromRequest(headers http.Header, body []byte) string {
	for _, name := range []string{"X-Codex-Installation-Id", "X-Codex-Installation-ID"} {
		if headers != nil {
			if value := normalizeNewAPIPolicyInstallationID(headers.Get(name)); value != "" {
				return value
			}
		}
	}
	if value := findNewAPIPolicyInstallationID(body, 0); value != "" {
		return value
	}
	return ""
}

func normalizeNewAPIPolicyInstallationID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 256 || strings.ContainsAny(value, "\r\n\x00") {
		return ""
	}
	return value
}

func findNewAPIPolicyInstallationID(raw []byte, depth int) string {
	if depth > 3 || len(raw) == 0 || !gjson.ValidBytes(raw) {
		return ""
	}
	result := gjson.ParseBytes(raw)
	if result.Type == gjson.String {
		text := strings.TrimSpace(result.String())
		if text == "" || !gjson.Valid(text) {
			return ""
		}
		return findNewAPIPolicyInstallationID([]byte(text), depth+1)
	}
	if !result.IsObject() {
		return ""
	}
	for _, key := range []string{"installation_id", "x-codex-installation-id", "x_codex_installation_id"} {
		if value := normalizeNewAPIPolicyInstallationID(result.Get(key).String()); value != "" {
			return value
		}
	}
	for _, key := range []string{"x-codex-turn-metadata", "x_codex_turn_metadata", "client_metadata"} {
		if nested := result.Get(key); nested.Exists() && !nested.IsArray() {
			if value := findNewAPIPolicyInstallationID([]byte(nested.Raw), depth+1); value != "" {
				return value
			}
		}
	}
	return ""
}

func normalizeNewAPIPolicySessionID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 1024 || strings.ContainsAny(value, "\r\n") {
		return ""
	}
	return value
}

func rawNewAPIPolicyJSONString(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if err := common2.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return normalizeNewAPIPolicySessionID(value)
}

func rawNewAPIPolicyConversationID(raw []byte) string {
	if value := rawNewAPIPolicyJSONString(raw); value != "" {
		return value
	}
	var value struct {
		ID string `json:"id"`
	}
	if len(raw) == 0 || common2.Unmarshal(raw, &value) != nil {
		return ""
	}
	return normalizeNewAPIPolicySessionID(value.ID)
}

func rawNewAPIPolicyMetadataSessionID(raw []byte) string {
	var value struct {
		ConversationID string `json:"conversation_id"`
		SessionID      string `json:"session_id"`
	}
	if len(raw) == 0 || common2.Unmarshal(raw, &value) != nil {
		return ""
	}
	if sessionID := normalizeNewAPIPolicySessionID(value.ConversationID); sessionID != "" {
		return sessionID
	}
	return normalizeNewAPIPolicySessionID(value.SessionID)
}

func newAPIPolicySessionFingerprint(secret, platformID, userID, sessionID string) string {
	sessionID = normalizeNewAPIPolicySessionID(sessionID)
	if sessionID == "" {
		return ""
	}
	canonical := strings.Join([]string{"policy-session-v1", strings.TrimSpace(platformID), strings.TrimSpace(userID), sessionID}, "\n")
	fingerprint := newAPIHMAC(secret, canonical)
	if len(fingerprint) < 32 {
		return ""
	}
	return fingerprint[:32]
}

func newAPIPolicyRootSessionFingerprint(platformID, userID, sessionID string) string {
	sessionID = normalizeNewAPIPolicyRootSessionValue(sessionID)
	platformID = strings.ToLower(strings.TrimSpace(platformID))
	userID = strings.TrimSpace(userID)
	if sessionID == "" || platformID == "" || userID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		"policy-root-session-v1", platformID, userID, sessionID,
	}, "\x00")))
	return hex.EncodeToString(sum[:16])
}

func loadNewAPIPolicyConfig() (newAPIPolicyConfig, error) {
	if saved, ok, err := savedNewAPIPolicySettings(); ok || err != nil {
		if err != nil {
			return newAPIPolicyConfig{}, err
		}
		return saved.runtime(), nil
	}
	return loadEnvNewAPIPolicyConfig()
}

func loadEnvNewAPIPolicyConfig() (newAPIPolicyConfig, error) {
	enabled, err := policyEnvBool("CODEX2API_POLICY_ENABLED", false)
	if err != nil || !enabled {
		return newAPIPolicyConfig{Enabled: enabled}, err
	}
	identityEnabled, err := policyEnvBool("CODEX2API_POLICY_IDENTITY_FORWARD_ENABLED", true)
	if err != nil || !identityEnabled {
		return newAPIPolicyConfig{Enabled: false}, err
	}
	enforcement, err := loadNewAPIPolicyEnforcementConfig()
	if err != nil {
		return newAPIPolicyConfig{}, err
	}
	cfg := newAPIPolicyConfig{Enabled: true, Enforcement: enforcement}

	rawBindings := strings.TrimSpace(os.Getenv("CODEX2API_POLICY_BINDINGS"))
	if rawBindings != "" {
		var bindings []newAPIPolicyBinding
		if err := common2.Unmarshal([]byte(rawBindings), &bindings); err != nil {
			return newAPIPolicyConfig{}, fmt.Errorf("parse CODEX2API_POLICY_BINDINGS: %w", err)
		}
		for i := range bindings {
			if strings.TrimSpace(bindings[i].CodexKeyFingerprint) == "" {
				return newAPIPolicyConfig{}, fmt.Errorf("invalid CODEX2API_POLICY_BINDINGS[%d]: codex_key_fingerprint is required", i)
			}
			if err := normalizeNewAPIPolicyBinding(&bindings[i]); err != nil {
				return newAPIPolicyConfig{}, fmt.Errorf("invalid CODEX2API_POLICY_BINDINGS[%d]: %w", i, err)
			}
		}
		cfg.Bindings = bindings
		return cfg, nil
	}

	secret := strings.TrimSpace(os.Getenv("CODEX2API_POLICY_SECRET"))
	targets, err := parseLegacyPolicyTargets(os.Getenv("CODEX2API_POLICY_TARGETS"))
	if err != nil {
		return newAPIPolicyConfig{}, err
	}
	if secret == "" && len(targets) == 0 {
		return cfg, nil
	}
	if len(secret) < 32 {
		return newAPIPolicyConfig{}, fmt.Errorf("CODEX2API_POLICY_SECRET must contain at least 32 characters")
	}
	platformID := strings.TrimSpace(os.Getenv("CODEX2API_POLICY_PLATFORM_ID"))
	if platformID == "" {
		platformID = "newapi"
	}
	bindings := make([]newAPIPolicyBinding, 0, len(targets))
	for _, target := range targets {
		binding := newAPIPolicyBinding{
			PlatformID: platformID,
			Target:     target,
			Secret:     secret,
			Enabled:    true,
		}
		if err := normalizeNewAPIPolicyBinding(&binding); err != nil {
			return newAPIPolicyConfig{}, fmt.Errorf("invalid CODEX2API_POLICY_TARGETS entry: %w", err)
		}
		bindings = append(bindings, binding)
	}
	cfg.Bindings = bindings
	return cfg, nil
}

func loadNewAPIPolicyEnforcementConfig() (newAPIPolicyEnforcementConfig, error) {
	auditEnabled, err := policyEnvBool("CODEX2API_POLICY_AUDIT_ENABLED", true)
	if err != nil {
		return newAPIPolicyEnforcementConfig{}, err
	}
	strikeEnabled, err := policyEnvBool("CODEX2API_POLICY_STRIKE_ENABLED", false)
	if err != nil {
		return newAPIPolicyEnforcementConfig{}, err
	}
	accountBanEnabled, err := policyEnvBool("CODEX2API_POLICY_ACCOUNT_BAN_ENABLED", false)
	if err != nil {
		return newAPIPolicyEnforcementConfig{}, err
	}
	deviceBlockEnabled, err := policyEnvBool("CODEX2API_POLICY_IP_BLOCK_ENABLED", false)
	if err != nil {
		return newAPIPolicyEnforcementConfig{}, err
	}
	if (accountBanEnabled || deviceBlockEnabled) && !strikeEnabled {
		return newAPIPolicyEnforcementConfig{}, fmt.Errorf("CODEX2API_POLICY_STRIKE_ENABLED must be true before enabling account or IP penalties")
	}
	banAfter, err := policyEnvInt("CODEX2API_POLICY_BAN_AFTER", 2, 1, 1000)
	if err != nil {
		return newAPIPolicyEnforcementConfig{}, err
	}
	windowSeconds, err := policyEnvInt("CODEX2API_POLICY_WINDOW_SECONDS", 7*24*60*60, 60, 31536000)
	if err != nil {
		return newAPIPolicyEnforcementConfig{}, err
	}
	return newAPIPolicyEnforcementConfig{
		AuditEnabled: auditEnabled, StrikeEnabled: strikeEnabled,
		AccountBanEnabled: accountBanEnabled, DeviceBlockEnabled: deviceBlockEnabled,
		BanAfter: banAfter, WindowSeconds: windowSeconds,
	}, nil
}

func policyEnvBool(name string, defaultValue bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return defaultValue, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return value, nil
}

func policyEnvInt(name string, defaultValue int, minimum int, maximum int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return defaultValue, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", name, minimum, maximum)
	}
	return value, nil
}

func normalizeNewAPIPolicyBinding(binding *newAPIPolicyBinding) error {
	if binding == nil {
		return fmt.Errorf("binding is nil")
	}
	binding.PlatformID = strings.ToLower(strings.TrimSpace(binding.PlatformID))
	if !validNewAPIPlatformID(binding.PlatformID) {
		return fmt.Errorf("platform_id must match ^[a-z0-9][a-z0-9_-]{0,31}$")
	}
	binding.Target = strings.TrimSpace(binding.Target)
	if _, err := parsePolicyTarget(binding.Target); err != nil {
		return err
	}
	binding.CodexKeyFingerprint = strings.ToLower(strings.TrimSpace(binding.CodexKeyFingerprint))
	if binding.CodexKeyFingerprint != "" {
		decoded, err := hex.DecodeString(binding.CodexKeyFingerprint)
		if err != nil || len(decoded) != sha256.Size {
			return fmt.Errorf("codex_key_fingerprint must be a SHA-256 lowercase hexadecimal value")
		}
	}
	binding.Secret = strings.TrimSpace(binding.Secret)
	if len(binding.Secret) < 32 {
		return fmt.Errorf("secret must contain at least 32 characters")
	}
	binding.Profile = strings.ToLower(strings.TrimSpace(binding.Profile))
	if binding.Profile == "" {
		binding.Profile = "balanced"
	}
	switch binding.Profile {
	case "balanced", "strict", "research":
	default:
		return fmt.Errorf("profile must be balanced, strict, or research")
	}
	binding.Mode = strings.ToLower(strings.TrimSpace(binding.Mode))
	if binding.Mode == "" {
		binding.Mode = "shadow"
	}
	switch binding.Mode {
	case "off", "shadow", "warn", "enforce":
	default:
		return fmt.Errorf("mode must be off, shadow, warn, or enforce")
	}
	return nil
}

func validNewAPIPlatformID(value string) bool {
	if len(value) == 0 || len(value) > 32 {
		return false
	}
	for i, char := range value {
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || i > 0 && (char == '_' || char == '-') {
			continue
		}
		return false
	}
	return true
}

func parseLegacyPolicyTargets(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if strings.HasPrefix(raw, "[") {
		var targets []string
		if err := common2.Unmarshal([]byte(raw), &targets); err != nil {
			return nil, fmt.Errorf("parse CODEX2API_POLICY_TARGETS: %w", err)
		}
		return targets, nil
	}
	return strings.FieldsFunc(raw, func(char rune) bool {
		return char == ',' || char == ';' || char == '\n' || char == '\r'
	}), nil
}

func matchNewAPIPolicyBinding(bindings []newAPIPolicyBinding, actual *url.URL, apiKey string) (newAPIPolicyBinding, bool) {
	keyDigest := sha256.Sum256([]byte(strings.TrimSpace(apiKey)))
	keyFingerprint := hex.EncodeToString(keyDigest[:])
	for _, binding := range bindings {
		if !binding.Enabled || !policyTargetMatches(binding.Target, actual) {
			continue
		}
		if binding.CodexKeyFingerprint != "" && !hmac.Equal([]byte(binding.CodexKeyFingerprint), []byte(keyFingerprint)) {
			continue
		}
		return binding, true
	}
	return newAPIPolicyBinding{}, false
}

// IsCodex2APIPolicyDestination reports whether an exact upstream destination
// and key are covered by an enabled Codex2API policy binding. Root-channel
// routing uses this guard so its model-ability exception can never apply to an
// unrelated provider channel.
func IsCodex2APIPolicyDestination(baseURL, apiKey string) bool {
	return Codex2APIPolicyDestinationStatus(baseURL, apiKey) == "matched"
}

// Codex2ImageScope resolves the selected channel on every attempt. The body
// threshold needs only a bound destination. Cross-request reuse additionally
// requires an explicit, coherent conversation, never a prompt cache key.
func Codex2ImageScope(c *gin.Context, info *relaycommon.RelayInfo) ([32]byte, bool) {
	if info == nil || info.ChannelMeta == nil || !IsCodex2APIPolicyDestination(info.ChannelBaseUrl, info.ApiKey) {
		return [32]byte{}, false
	}
	if info.UserId <= 0 || info.ChannelId <= 0 {
		return [32]byte{}, true
	}
	session := analyzeNewAPIPolicyRootSession(c, info, "")
	if session.state != newAPIPolicyRootSessionResolved || session.rootID == "" || session.turnLineageConflict ||
		(session.relation == newAPIPolicyRootSessionRelationRelated && session.threadID == "") {
		return [32]byte{}, true
	}
	// Keep sibling agents, users, tokens and channel retries in separate scopes.
	key := fmt.Sprintf("img.v2/%d/%d/%d/%q/%q/%q/%x", info.UserId, info.TokenId, info.ChannelId, session.rootID, session.threadID, info.ChannelBaseUrl, sha256.Sum256([]byte(info.ApiKey)))
	return sha256.Sum256([]byte(key)), true
}

// NewCodex2APIPolicyDestinationMatcher takes one request-local configuration
// snapshot when routing must inspect several channels. It avoids decoding the
// same policy settings for every candidate; no snapshot survives the request.
func NewCodex2APIPolicyDestinationMatcher() func(baseURL, apiKey string) bool {
	cfg, err := loadNewAPIPolicyConfig()
	if err != nil || !cfg.Enabled || len(cfg.Bindings) == 0 {
		return func(string, string) bool { return false }
	}
	return func(baseURL, apiKey string) bool {
		return codex2APIPolicyDestinationStatus(cfg, baseURL, apiKey) == "matched"
	}
}

// Codex2APIPolicyDestinationStatus explains why a selected NewAPI channel is
// or is not covered by an enabled Codex2API policy binding. It intentionally
// returns only bounded category names and never exposes targets, secrets or
// API-key fingerprints, so callers can safely include it in diagnostics.
func Codex2APIPolicyDestinationStatus(baseURL, apiKey string) string {
	cfg, err := loadNewAPIPolicyConfig()
	if err != nil {
		return "policy_config_invalid"
	}
	if !cfg.Enabled {
		return "policy_disabled"
	}
	return codex2APIPolicyDestinationStatus(cfg, baseURL, apiKey)
}

func codex2APIPolicyDestinationStatus(cfg newAPIPolicyConfig, baseURL, apiKey string) string {
	actual, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || actual == nil || actual.Host == "" {
		return "channel_base_url_invalid"
	}
	keyDigest := sha256.Sum256([]byte(strings.TrimSpace(apiKey)))
	keyFingerprint := hex.EncodeToString(keyDigest[:])
	targetMatched := false
	for _, binding := range cfg.Bindings {
		if !binding.Enabled || !policyTargetMatches(binding.Target, actual) {
			continue
		}
		targetMatched = true
		if binding.CodexKeyFingerprint == "" || hmac.Equal([]byte(binding.CodexKeyFingerprint), []byte(keyFingerprint)) {
			return "matched"
		}
	}
	if targetMatched {
		return "channel_key_not_bound"
	}
	return "channel_target_not_bound"
}

func policyTargetMatches(rawTarget string, actual *url.URL) bool {
	target, err := parsePolicyTarget(rawTarget)
	if err != nil || actual == nil || !policySchemesMatch(target.Scheme, actual.Scheme) {
		return false
	}
	if !strings.EqualFold(target.Hostname(), actual.Hostname()) || policyURLPort(target) != policyURLPort(actual) {
		return false
	}
	targetPath := strings.TrimSuffix(target.EscapedPath(), "/")
	if targetPath == "" {
		return true
	}
	actualPath := strings.TrimSuffix(actual.EscapedPath(), "/")
	return actualPath == targetPath || strings.HasPrefix(actualPath, targetPath+"/")
}

func parsePolicyTarget(rawTarget string) (*url.URL, error) {
	target, err := url.Parse(strings.TrimSpace(rawTarget))
	if err != nil {
		return nil, fmt.Errorf("parse target: %w", err)
	}
	if target.Scheme != "http" && target.Scheme != "https" && target.Scheme != "ws" && target.Scheme != "wss" {
		return nil, fmt.Errorf("target must use http, https, ws, or wss")
	}
	if target.Hostname() == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" {
		return nil, fmt.Errorf("target must be an absolute URL without credentials, query, or fragment")
	}
	return target, nil
}

func policySchemesMatch(left string, right string) bool {
	normalize := func(value string) string {
		switch strings.ToLower(value) {
		case "ws":
			return "http"
		case "wss":
			return "https"
		default:
			return strings.ToLower(value)
		}
	}
	return normalize(left) == normalize(right)
}

func policyURLPort(value *url.URL) string {
	if value.Port() != "" {
		return value.Port()
	}
	switch strings.ToLower(value.Scheme) {
	case "http", "ws":
		return "80"
	case "https", "wss":
		return "443"
	default:
		return ""
	}
}

func requestBodySHA256(req *http.Request, requestBody io.Reader) (string, error) {
	hash := sha256.New()
	if req != nil && req.GetBody != nil {
		copyBody, err := req.GetBody()
		if err != nil {
			return "", err
		}
		_, copyErr := io.Copy(hash, copyBody)
		closeErr := copyBody.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return hex.EncodeToString(hash.Sum(nil)), nil
	}
	if requestBody == nil {
		return hex.EncodeToString(hash.Sum(nil)), nil
	}
	if source, ok := requestBody.(interface{ SourceReader() io.Reader }); ok {
		requestBody = source.SourceReader()
	}
	seeker, ok := requestBody.(io.ReadSeeker)
	if !ok {
		return "", fmt.Errorf("outbound body is not rewindable")
	}
	position, err := seeker.Seek(0, io.SeekCurrent)
	if err != nil {
		return "", err
	}
	if _, err := seeker.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if _, err := io.Copy(hash, seeker); err != nil {
		_, _ = seeker.Seek(position, io.SeekStart)
		return "", err
	}
	if _, err := seeker.Seek(position, io.SeekStart); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func originalNewAPIRequestPath(c *gin.Context) string {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return ""
	}
	path := c.Request.URL.EscapedPath()
	if path == "" {
		return "/"
	}
	return path
}

func newAPIHMAC(secret string, canonical string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(canonical))
	return hex.EncodeToString(mac.Sum(nil))
}
