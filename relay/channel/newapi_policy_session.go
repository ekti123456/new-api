package channel

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	common2 "github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/internal/codexfork"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

const maxNewAPIPolicyEmbeddedMetadataBytes = 1 << 20

const (
	chatClientMetadataKey  = "newapi_chat_client_metadata"
	confirmedChatThreadKey = "newapi_confirmed_chat_thread"
)

const (
	newAPIPolicyRootSessionResolved        = "resolved"
	newAPIPolicyRootSessionConflict        = "conflict"
	newAPIPolicyRootSessionUnavailable     = "unavailable"
	newAPIPolicyRootSessionRelationRoot    = "root"
	newAPIPolicyRootSessionRelationRelated = "related"
)

type newAPIPolicyLabelEvidence struct {
	value    string
	conflict bool
}

func (e *newAPIPolicyLabelEvidence) add(value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	if len(value) > 128 || strings.ContainsAny(value, "\r\n\x00") {
		e.conflict = true
		return
	}
	if e.value == "" {
		e.value = value
	} else if e.value != value {
		e.conflict = true
	}
}

func (e newAPIPolicyLabelEvidence) resolved() string {
	if e.conflict {
		return ""
	}
	return e.value
}

type newAPIPolicySessionEvidence struct {
	value            string
	sources          int
	conflict         bool
	nonCanonicalUUID bool
}

func (e newAPIPolicySessionEvidence) resolved() string {
	if e.conflict {
		return ""
	}
	return e.value
}

func (e *newAPIPolicySessionEvidence) add(value string) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return
	}
	if len(raw) != 36 {
		e.nonCanonicalUUID = true
	}
	value = normalizeNewAPIPolicyRootSessionValue(raw)
	if value == "" {
		e.conflict = true
		return
	}
	if e.value == "" {
		e.value = value
	} else if e.value != value {
		e.conflict = true
	}
	e.sources++
}

type newAPIPolicyTurnEvidence struct {
	value    string
	conflict bool
}

func (e *newAPIPolicyTurnEvidence) add(value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	parsed, err := uuid.Parse(value)
	if err != nil {
		e.conflict = true
		return
	}
	value = strings.ToLower(parsed.String())
	if e.value == "" {
		e.value = value
	} else if e.value != value {
		e.conflict = true
	}
}

func (e newAPIPolicyTurnEvidence) resolved() string {
	if e.conflict {
		return ""
	}
	return e.value
}

type newAPIPolicySubagentEvidence struct {
	present      bool
	broken       bool
	value        string
	valuePrimary bool
}

func (e *newAPIPolicySubagentEvidence) add(value string, primary bool) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return
	}
	value = normalizeNewAPIPolicySubagentKind(raw)
	if value == "" {
		e.broken = true
		return
	}
	// X-OpenAI-Subagent and subagent_kind describe related but different
	// namespaces. Their exact labels may legitimately differ (for example,
	// guardian vs approval); root resolution only needs corroboration that this
	// is a child request.
	e.present = true
	if e.value == "" || (primary && !e.valuePrimary) {
		e.value = raw
		e.valuePrimary = primary
	}
}

type newAPIPolicyCodexTurnMetadata struct {
	SessionID                 string `json:"session_id"`
	ThreadID                  string `json:"thread_id"`
	ClientRequestID           string `json:"client_request_id"`
	CodexClientRequestID      string `json:"x-client-request-id"`
	UnderscoreClientRequestID string `json:"x_client_request_id"`
	WindowID                  string `json:"window_id"`
	CodexWindowID             string `json:"x-codex-window-id"`
	UnderscoreWindowID        string `json:"x_codex_window_id"`
	ParentThreadID            string `json:"parent_thread_id"`
	ForkedFromThreadID        string `json:"forked_from_thread_id"`
	TurnID                    string `json:"turn_id"`
	ParentTurnID              string `json:"parent_turn_id"`
	RootTurnID                string `json:"root_turn_id"`
	TurnTrigger               string `json:"turn_trigger"`
	CodexParentThreadID       string `json:"x-codex-parent-thread-id"`
	UnderscoreParentThreadID  string `json:"x_codex_parent_thread_id"`
	SubagentKind              string `json:"subagent_kind"`
	OpenAISubagent            string `json:"x-openai-subagent"`
	UnderscoreOpenAISubagent  string `json:"x_openai_subagent"`
	ThreadSource              string `json:"thread_source"`
	RequestKind               string `json:"request_kind"`
}

type newAPIPolicyCodexClientMetadata struct {
	SessionID                 string          `json:"session_id"`
	ThreadID                  string          `json:"thread_id"`
	ClientRequestID           string          `json:"client_request_id"`
	CodexClientRequestID      string          `json:"x-client-request-id"`
	UnderscoreClientRequestID string          `json:"x_client_request_id"`
	WindowID                  string          `json:"window_id"`
	CodexWindowID             string          `json:"x-codex-window-id"`
	UnderscoreWindowID        string          `json:"x_codex_window_id"`
	ParentThreadID            string          `json:"parent_thread_id"`
	ForkedFromThreadID        string          `json:"forked_from_thread_id"`
	TurnID                    string          `json:"turn_id"`
	ParentTurnID              string          `json:"parent_turn_id"`
	RootTurnID                string          `json:"root_turn_id"`
	TurnTrigger               string          `json:"turn_trigger"`
	CodexParentThreadID       string          `json:"x-codex-parent-thread-id"`
	UnderscoreParentThreadID  string          `json:"x_codex_parent_thread_id"`
	SubagentKind              string          `json:"subagent_kind"`
	OpenAISubagent            string          `json:"x-openai-subagent"`
	UnderscoreOpenAISubagent  string          `json:"x_openai_subagent"`
	CodexTurnMetadata         json.RawMessage `json:"x-codex-turn-metadata"`
	UnderscoreTurnMetadata    json.RawMessage `json:"x_codex_turn_metadata"`
	NestedClientMetadata      json.RawMessage `json:"client_metadata"`
	ThreadSource              string          `json:"thread_source"`
	RequestKind               string          `json:"request_kind"`
}

type newAPIPolicyRootSessionEvidence struct {
	harnessSession string
	headerSessions newAPIPolicySessionEvidence
	parents        newAPIPolicySessionEvidence
	forkedFrom     newAPIPolicySessionEvidence
	metadataRoots  newAPIPolicySessionEvidence
	threads        newAPIPolicySessionEvidence
	clientRequests newAPIPolicySessionEvidence
	windows        newAPIPolicySessionEvidence
	windowIDs      newAPIPolicySessionEvidence
	turns          newAPIPolicyTurnEvidence
	parentTurns    newAPIPolicyTurnEvidence
	rootTurns      newAPIPolicyTurnEvidence
	subagents      newAPIPolicySubagentEvidence
	threadSources  newAPIPolicyLabelEvidence
	requestKinds   newAPIPolicyLabelEvidence
	turnTriggers   newAPIPolicyLabelEvidence
	metadataBroken bool
}

type newAPIPolicyRootSessionResolution struct {
	harnessSession      string
	confirmedChatThread bool
	reason              string
	independentRoot     bool
	userSideChat        bool
	forkGraph           string
	policyParentID      string
	rootID              string
	threadID            string
	windowID            string
	forkedFromID        string
	turnID              string
	parentTurnID        string
	rootTurnID          string
	turnTrigger         string
	turnLineageConflict bool
	state               string
	relation            string
	threadSource        string
	requestKind         string
	subagentKind        string
}

// CodexRootSessionResolution is the distribution-safe subset of the native
// Codex graph analysis. Related is true only when a coherent root/leaf graph,
// parent/fork carrier, or subagent marker proves that this is a derived request;
// thread_source alone is never sufficient.
type CodexRootSessionResolution struct {
	// A candidate alone confers no relationship or model privileges. The
	// distributor must verify the prior, exact user/token/channel binding.
	ChatThreadCandidate bool
	IndependentRoot     bool
	PolicyParentID      string
	ParentThreadPresent bool
	SessionID           string
	RootID              string
	ThreadID            string
	WindowID            string
	ForkedFromID        string
	TurnID              string
	ParentTurnID        string
	RootTurnID          string
	TurnTrigger         string
	TurnLineageConflict bool
	ThreadSourceInvalid bool
	IdentityConflict    bool
	Resolved            bool
	Related             bool
	ThreadSource        string
	RequestKind         string
	SubagentKind        string
}

// IsCodexBackgroundRequest classifies transport metadata only. Resolving the
// upstream account or proving a parent session belongs to Codex2API, not this
// gateway. NewAPI still applies authentication and configured channel access.
func IsCodexBackgroundRequest(resolution CodexRootSessionResolution) bool {
	source := strings.TrimSpace(resolution.ThreadSource)
	return source != "" && !strings.EqualFold(source, "user") || strings.TrimSpace(resolution.SubagentKind) != ""
}

const codexPassiveRootSessionOverrideContextKey = "newapi_codex_passive_root_session_override_v1"

type codexPassiveRootSessionOverride struct {
	rootID       string
	relation     string
	feature      string
	threadSource string
	requestKind  string
	subagentKind string
	labelsSet    bool
}

// ResolveCodexRootSessionForDistribution resolves the same native graph used
// by signed policy metadata before channel selection. Parsing the reusable body
// preserves it for the relay handler that follows.
func ResolveCodexRootSessionForDistribution(c *gin.Context) CodexRootSessionResolution {
	var request struct {
		dto.OpenAIResponsesRequest
		CompactionTrigger json.RawMessage `json:"compaction_trigger"`
		ResponseID        json.RawMessage `json:"response_id"`
	}
	info := &relaycommon.RelayInfo{}
	if c != nil {
		err := common2.UnmarshalBodyReusable(c, &request)
		if err == nil {
			info.Request = &request.OpenAIResponsesRequest
			trigger := bytes.TrimSpace(request.CompactionTrigger)
			if len(trigger) > 0 && !bytes.Equal(trigger, []byte("null")) && !bytes.Equal(trigger, []byte("false")) {
				c.Set(common2.CodexProtocolCompactionKey, true)
			}
		}
		// Chat DTOs discard client_metadata during conversion. Retain this
		// bounded field for policy signing only, without changing the payload.
		if isChatCompletionIngress(c) {
			raw := request.ClientMetadata
			if err != nil {
				// Some Chat fields have a different type in the Responses DTO.
				var chat struct {
					ClientMetadata json.RawMessage `json:"client_metadata"`
				}
				if common2.UnmarshalBodyReusable(c, &chat) == nil {
					raw = chat.ClientMetadata
				}
			}
			if len(raw) > maxNewAPIPolicyEmbeddedMetadataBytes {
				c.Set(chatClientMetadataKey, chatMetadata{invalid: true})
			} else {
				c.Set(chatClientMetadataKey, chatMetadata{
					raw: raw,
					standalone: err == nil && request.PreviousResponseID == "" && len(request.Conversation) == 0 &&
						len(request.ContextManagement) == 0 && len(request.ResponseID) == 0 && len(request.CompactionTrigger) == 0,
				})
			}
		}
	}
	stableSessionID := newAPIPolicyStableSessionID(c, info)
	resolution := applyCodexPassiveRootSessionOverride(c, analyzeNewAPIPolicyRootSession(c, info, stableSessionID))
	if resolution.independentRoot && c != nil {
		c.Set(independentCodexPolicyParentKey, resolution.policyParentID)
		if err := projectIndependentCodexRoot(c, resolution.rootID, resolution.turnID); err != nil {
			resolution.state = newAPIPolicyRootSessionConflict
		}
	}
	evidence := collectNewAPIPolicyRootSessionEvidence(c, info)
	session := evidence.headerSessions
	session.add(evidence.metadataRoots.resolved())
	if evidence.conflict() || evidence.headerSessions.nonCanonicalUUID || evidence.metadataRoots.nonCanonicalUUID {
		session.conflict = true
	}
	return CodexRootSessionResolution{
		ChatThreadCandidate: resolution.state == newAPIPolicyRootSessionConflict && evidence.isUnlinkedChatThread(c),
		IndependentRoot:     resolution.independentRoot || independentCodexRootVersion(c) == codexfork.Version,
		PolicyParentID:      independentCodexPolicyParent(c),
		ParentThreadPresent: evidence.parents.resolved() != "",
		SessionID:           session.resolved(),
		RootID:              resolution.rootID,
		ThreadID:            resolution.threadID,
		WindowID:            resolution.windowID,
		ForkedFromID:        resolution.forkedFromID,
		TurnID:              resolution.turnID,
		ParentTurnID:        resolution.parentTurnID,
		RootTurnID:          resolution.rootTurnID,
		TurnTrigger:         resolution.turnTrigger,
		TurnLineageConflict: resolution.turnLineageConflict,
		ThreadSourceInvalid: evidence.threadSources.conflict,
		IdentityConflict:    resolution.state == newAPIPolicyRootSessionConflict,
		Resolved:            resolution.state == newAPIPolicyRootSessionResolved,
		Related:             resolution.relation == newAPIPolicyRootSessionRelationRelated,
		ThreadSource:        resolution.threadSource,
		RequestKind:         resolution.requestKind,
		SubagentKind:        resolution.subagentKind,
	}
}

// SetCodexPassiveRootSessionOverride associates a tightly classified Codex
// metadata generation with the recent root request selected by NewAPI. The
// override is applied again when signed policy metadata is created, so
// Codex2API receives the same verified root fingerprint and can keep the
// passive generation on the root account.
func SetCodexPassiveRootSessionOverride(c *gin.Context, rootID, feature string) bool {
	feature = strings.TrimSpace(feature)
	if feature == "" {
		return false
	}
	return setCodexRootSessionOverride(c, rootID, newAPIPolicyRootSessionRelationRelated, feature)
}

// SetCodexTurnRootSessionOverride reapplies a verified turn-to-root mapping
// when policy metadata is assembled after distribution. Root retries retain
// root ownership; internal descendants are explicitly marked related.
func SetCodexTurnRootSessionOverride(c *gin.Context, rootID string, related bool, feature, threadSource, requestKind, subagentKind string) bool {
	relation := newAPIPolicyRootSessionRelationRoot
	if related {
		relation = newAPIPolicyRootSessionRelationRelated
		feature = strings.TrimSpace(feature)
	} else {
		feature = ""
	}
	override := codexPassiveRootSessionOverride{
		rootID: rootID, relation: relation, feature: feature,
		threadSource: strings.TrimSpace(threadSource), requestKind: strings.TrimSpace(requestKind),
		subagentKind: strings.TrimSpace(subagentKind), labelsSet: true,
	}
	if invalidNewAPIPolicyOverrideLabel(override.threadSource, 128) ||
		invalidNewAPIPolicyOverrideLabel(override.requestKind, 128) ||
		invalidNewAPIPolicyOverrideLabel(override.subagentKind, 64) {
		return false
	}
	return setCodexRootSessionOverrideValue(c, override)
}

func invalidNewAPIPolicyOverrideLabel(value string, maxLength int) bool {
	return len(value) > maxLength || strings.ContainsAny(value, "\r\n\x00")
}

func setCodexRootSessionOverride(c *gin.Context, rootID, relation, feature string) bool {
	return setCodexRootSessionOverrideValue(c, codexPassiveRootSessionOverride{
		rootID: rootID, relation: relation, feature: strings.TrimSpace(feature),
	})
}

func setCodexRootSessionOverrideValue(c *gin.Context, override codexPassiveRootSessionOverride) bool {
	override.rootID = normalizeNewAPIPolicyRootSessionValue(override.rootID)
	if c == nil || override.rootID == "" ||
		(override.relation != newAPIPolicyRootSessionRelationRoot && override.relation != newAPIPolicyRootSessionRelationRelated) {
		return false
	}
	c.Set(codexPassiveRootSessionOverrideContextKey, override)
	if observation, ok := common2.GetCodexRequestClassification(c); ok {
		if override.labelsSet {
			observation.ThreadSource, observation.RequestKind, observation.SubagentKind = override.threadSource, override.requestKind, override.subagentKind
		}
		common2.ObserveCodexRequestClassification(c, observation.ThreadSource, observation.RequestKind, observation.SubagentKind, newAPIPolicyRootSessionResolved, override.relation == newAPIPolicyRootSessionRelationRelated)
	}
	return true
}

func codexPassiveRootSessionOverrideFeature(c *gin.Context) string {
	if c == nil {
		return ""
	}
	raw, found := c.Get(codexPassiveRootSessionOverrideContextKey)
	override, ok := raw.(codexPassiveRootSessionOverride)
	if !found || !ok {
		return ""
	}
	return strings.TrimSpace(override.feature)
}

// CodexPassiveRootSessionOverrideFeature reports the field-classified passive
// route attached before channel selection. Callers use only its presence; the
// exact label is forwarded for observability and compatibility.
func CodexPassiveRootSessionOverrideFeature(c *gin.Context) string {
	return codexPassiveRootSessionOverrideFeature(c)
}

func applyCodexPassiveRootSessionOverride(c *gin.Context, resolution newAPIPolicyRootSessionResolution) newAPIPolicyRootSessionResolution {
	if c == nil {
		return resolution
	}
	common2.ObserveCodexRequestClassification(c, resolution.threadSource, resolution.requestKind, resolution.subagentKind, resolution.state, resolution.relation == newAPIPolicyRootSessionRelationRelated, resolution.reason)
	defer func() {
		common2.ObserveCodexRequestClassification(c, resolution.threadSource, resolution.requestKind, resolution.subagentKind, resolution.state, resolution.relation == newAPIPolicyRootSessionRelationRelated, resolution.reason)
	}()
	raw, found := c.Get(codexPassiveRootSessionOverrideContextKey)
	override, ok := raw.(codexPassiveRootSessionOverride)
	if !found || !ok || override.rootID == "" ||
		(override.relation != newAPIPolicyRootSessionRelationRoot && override.relation != newAPIPolicyRootSessionRelationRelated) {
		return resolution
	}
	resolution.rootID = override.rootID
	resolution.state = newAPIPolicyRootSessionResolved
	resolution.reason = ""
	resolution.relation = override.relation
	if override.labelsSet {
		resolution.threadSource = override.threadSource
		resolution.requestKind = override.requestKind
		resolution.subagentKind = override.subagentKind
	}
	return resolution
}

// ClassifyUnlinkedCodexSystemRequest recognizes the independent system thread
// used by project metadata generation. Other independent non-user sources are
// complete roots of their own and must not be attached to a recent user/token
// route merely because they are not user-authored.
func ClassifyUnlinkedCodexSystemRequest(resolution CodexRootSessionResolution) (string, bool) {
	if !resolution.Resolved || resolution.Related || strings.TrimSpace(resolution.RootID) == "" ||
		!strings.EqualFold(strings.TrimSpace(resolution.ThreadSource), "system") {
		return "", false
	}
	return "system_passive", true
}

// ClassifyUnlinkedCodexThreadTitleRequest recognizes the fresh, independent
// native thread used for title generation. Its root is intentionally resolved
// by the temporal bridge in the distributor; only the stable protocol fields
// below may opt a request into that path.
func ClassifyUnlinkedCodexThreadTitleRequest(resolution CodexRootSessionResolution) (string, bool) {
	if !resolution.Resolved || resolution.Related || strings.TrimSpace(resolution.RootID) == "" ||
		!strings.EqualFold(resolution.ThreadSource, "thread_title") {
		return "", false
	}
	return "related_internal", true
}

func ClassifyUnlinkedCodexAmbientSuggestionRequest(resolution CodexRootSessionResolution) (string, bool) {
	if !resolution.Resolved || resolution.Related || strings.TrimSpace(resolution.RootID) == "" ||
		!strings.EqualFold(strings.TrimSpace(resolution.ThreadSource), "ambient_suggestions") {
		return "", false
	}
	return "related_internal", true
}

// ClassifyUnlinkedCodexThreadSummaryRequest recognizes the fresh ephemeral
// summary thread. Current Codex clients do not attach a parent/fork lineage, so
// distribution keeps using the bounded recent-root bridge for this one source.
func ClassifyUnlinkedCodexThreadSummaryRequest(resolution CodexRootSessionResolution) (string, bool) {
	if !resolution.Resolved || resolution.Related || strings.TrimSpace(resolution.RootID) == "" ||
		!strings.EqualFold(strings.TrimSpace(resolution.ThreadSource), "thread_summary") {
		return "", false
	}
	return "related_internal", true
}

// ClassifyForkedCodexNamingRequest recognizes only the canonical metadata
// lineage emitted by Codex for its ephemeral title/description forks. The
// standalone X-Codex-Forked-From-Thread-Id compatibility header is excluded
// from ForkedFromID and therefore cannot collapse an ordinary user fork.
func ClassifyForkedCodexNamingRequest(resolution CodexRootSessionResolution) (string, bool) {
	if !resolution.Resolved || !resolution.Related ||
		!validNewAPIPolicyRootSessionUUID(resolution.RootID) ||
		!validNewAPIPolicyRootSessionUUID(resolution.ForkedFromID) ||
		strings.EqualFold(strings.TrimSpace(resolution.RootID), strings.TrimSpace(resolution.ForkedFromID)) {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(resolution.ThreadSource)) {
	case "thread_title", "thread_description", "thread_title_reconsideration":
		return "related_internal", true
	default:
		return "", false
	}
}

// ClassifyLinkedCodexPassiveInternalRequest recognizes any non-user Codex child
// from the stable native root/leaf graph. Unknown future source labels and model
// names follow the same path; only the protocol fields decide classification.
func ClassifyLinkedCodexPassiveInternalRequest(resolution CodexRootSessionResolution) (string, bool) {
	threadSource := strings.TrimSpace(resolution.ThreadSource)
	if !resolution.Resolved || !resolution.Related || strings.TrimSpace(resolution.RootID) == "" ||
		threadSource == "" || strings.EqualFold(threadSource, "user") {
		return "", false
	}
	return "related_internal", true
}

// ClassifyCodexSessionAccountingBypass recognizes independent Codex-owned
// background roots. They may schedule normally, but must not become visible
// user/account windows. The raw source is retained in signed metadata.
func ClassifyCodexSessionAccountingBypass(resolution CodexRootSessionResolution) (string, bool) {
	threadSource := strings.TrimSpace(resolution.ThreadSource)
	if !resolution.Resolved || resolution.Related || strings.TrimSpace(resolution.RootID) == "" ||
		threadSource == "" || strings.EqualFold(threadSource, "user") {
		return "", false
	}
	if strings.EqualFold(threadSource, "system") {
		return "system_passive", true
	}
	return "independent_internal", true
}

// newAPIPolicyRootSessionID resolves the user-visible root conversation while
// preserving the legacy leaf identity separately. A child is collapsed only
// when an explicit parent or subagent marker proves that the differing leaf is
// part of a child request. Conflicting carriers omit the root identity entirely
// so a malformed request cannot merge two windows.
func newAPIPolicyRootSessionID(c *gin.Context, info *relaycommon.RelayInfo, currentSessionID string) (string, bool) {
	root, state := resolveNewAPIPolicyRootSessionID(c, info, currentSessionID)
	return root, state == newAPIPolicyRootSessionResolved
}

func resolveNewAPIPolicyRootSessionID(c *gin.Context, info *relaycommon.RelayInfo, currentSessionID string) (string, string) {
	resolution := analyzeNewAPIPolicyRootSession(c, info, currentSessionID)
	return resolution.rootID, resolution.state
}

func analyzeNewAPIPolicyRootSession(c *gin.Context, info *relaycommon.RelayInfo, currentSessionID string) newAPIPolicyRootSessionResolution {
	currentSessionID = normalizeNewAPIPolicyRootSessionValue(currentSessionID)
	evidence := collectNewAPIPolicyRootSessionEvidence(c, info)
	rootID, state := resolveNewAPIPolicyRootSessionEvidence(c, evidence, currentSessionID)
	confirmed := false
	if state == newAPIPolicyRootSessionConflict && evidence.isUnlinkedChatThread(c) {
		if proof, ok := confirmedChatThread(c); ok && proof.turn.RootID == evidence.headerSessions.value && proof.threadID == evidence.threads.value {
			rootID, state, confirmed = evidence.headerSessions.value, newAPIPolicyRootSessionResolved, true
		}
	}
	relation := ""
	if state == newAPIPolicyRootSessionResolved {
		leafID, leafConflict := newAPIPolicyOneLeaf(evidence)
		if !leafConflict && (evidence.parents.value != "" || evidence.forkedFrom.value != "" || evidence.subagents.present || (leafID != "" && leafID != rootID)) {
			relation = newAPIPolicyRootSessionRelationRelated
		} else {
			relation = newAPIPolicyRootSessionRelationRoot
		}
	}
	result := newAPIPolicyRootSessionResolution{
		harnessSession:      evidence.harnessSession,
		confirmedChatThread: confirmed,
		rootID:              rootID,
		threadID:            evidence.threads.resolved(),
		windowID:            evidence.windowIDs.resolved(),
		forkedFromID:        evidence.forkedFrom.value,
		turnID:              evidence.turns.resolved(),
		parentTurnID:        evidence.parentTurns.resolved(),
		rootTurnID:          evidence.rootTurns.resolved(),
		turnTrigger:         evidence.turnTriggers.resolved(),
		turnLineageConflict: evidence.turns.conflict || evidence.parentTurns.conflict || evidence.rootTurns.conflict,
		state:               state,
		relation:            relation,
		threadSource:        evidence.threadSources.resolved(),
		requestKind:         evidence.requestKinds.resolved(),
		subagentKind:        evidence.subagents.value,
	}
	if result.forkedFromID != "" {
		switch {
		case evidence.conflict() || evidence.threadSources.conflict || evidence.requestKinds.conflict || result.turnLineageConflict:
			result.forkGraph = "conflict"
		case evidence.metadataRoots.value == "":
			result.forkGraph = "missing_root"
		case result.threadID == "":
			result.forkGraph = "missing_thread"
		case result.threadID != result.rootID:
			result.forkGraph = "different_leaf"
		case coherentCodexFork(evidence):
			result.forkGraph = "self_root"
		default:
			result.forkGraph = "unconfirmed"
		}
	}
	// Distribution may normalize a sampling fork and a side chat to the
	// same user label. Keep evidence from the original graph before that
	// normalization. Never infer eligibility from the normalized role alone.
	result.userSideChat = result.threadSource == "tui_side_chat" && result.requestKind == "turn" &&
		result.state == newAPIPolicyRootSessionResolved && result.threadID == result.rootID &&
		result.windowID != "" && validNewAPIPolicyRootSessionUUID(result.turnID) &&
		!result.turnLineageConflict && !evidence.turnTriggers.conflict &&
		(result.turnTrigger == "" || result.turnTrigger == "composer" || result.turnTrigger == "composer_queue") &&
		coherentCodexFork(evidence)
	if result.userSideChat && info != nil {
		if req, ok := info.Request.(*dto.OpenAIResponsesRequest); ok && req != nil && req.Generate != nil && !*req.Generate {
			result.userSideChat = false
		}
	}
	if confirmed {
		result.reason = "chat_confirmed_root"
	} else if state == newAPIPolicyRootSessionConflict {
		result.reason = evidence.conflictReason()
	}
	// The desktop retains the creation source for the whole chat. An ordinary
	// composer turn starts its own user window, even when an agent created it.
	// Normalize only the routing role; never rewrite native client metadata.
	if result.threadSource == "agent_created_thread" &&
		(result.turnTrigger == "composer" || result.turnTrigger == "composer_queue") &&
		result.requestKind == "turn" && result.relation == newAPIPolicyRootSessionRelationRoot &&
		result.threadID == result.rootID && validNewAPIPolicyRootSessionUUID(result.threadID) &&
		!result.turnLineageConflict && result.parentTurnID == "" &&
		(result.rootTurnID == "" || result.rootTurnID == result.turnID) {
		result.threadSource = "user"
	}
	if state == newAPIPolicyRootSessionResolved && independentUserFork(evidence) {
		result.independentRoot = true
		result.policyParentID = result.forkedFromID
		result.relation = newAPIPolicyRootSessionRelationRoot
		result.forkedFromID, result.parentTurnID = "", ""
		result.rootTurnID = result.turnID
		result.threadSource = "user"
	}
	return result
}

const independentCodexRootKey = "codex_independent_root_version"
const independentCodexPolicyParentKey = "codex_independent_policy_parent"

func independentCodexPolicyParent(c *gin.Context) string {
	if c == nil {
		return ""
	}
	return c.GetString(independentCodexPolicyParentKey)
}

func independentCodexRootVersion(c *gin.Context) int {
	if c == nil {
		return 0
	}
	return c.GetInt(independentCodexRootKey)
}

// A user-created fork owns its own root. The old HTTP session is only a
// cache-affinity hint when it exactly names the declared source fork.
func independentUserFork(e newAPIPolicyRootSessionEvidence) bool {
	if !coherentCodexFork(e) {
		return false
	}
	source := e.threadSources.resolved()
	if source != "" && !strings.EqualFold(source, "user") {
		return false
	}
	if kind := e.requestKinds.resolved(); kind != "" && kind != "turn" && kind != "compaction" {
		return false
	}
	return true
}

func coherentCodexFork(e newAPIPolicyRootSessionEvidence) bool {
	leaf, conflict := newAPIPolicyOneLeaf(e)
	if conflict || e.conflict() || e.threadSources.conflict || e.requestKinds.conflict || e.subagents.present || e.subagents.broken {
		return false
	}
	return validNewAPIPolicyRootSessionUUID(leaf) && leaf == e.metadataRoots.value &&
		validNewAPIPolicyRootSessionUUID(e.forkedFrom.value) && e.forkedFrom.value != leaf &&
		(e.parents.value == "" || e.parents.value == e.forkedFrom.value) &&
		(e.headerSessions.value == "" || e.headerSessions.value == leaf || e.headerSessions.value == e.forkedFrom.value)
}

func projectIndependentCodexRoot(c *gin.Context, root, turn string) error {
	if independentCodexRootVersion(c) == codexfork.Version {
		return nil
	}
	storage, err := common2.GetBodyStorage(c)
	if err != nil {
		return err
	}
	body, err := storage.Bytes()
	if err != nil {
		return err
	}
	headers, projected, err := codexfork.Project(c.Request.Header, body, root, turn)
	if err != nil {
		return err
	}
	next, err := common2.CreateBodyStorage(projected)
	if err != nil {
		return err
	}
	common2.CleanupBodyStorage(c)
	c.Set(common2.KeyBodyStorage, next)
	c.Set(common2.KeyRequestBody, nil)
	c.Request.Body = io.NopCloser(next)
	c.Request.ContentLength = int64(len(projected))
	c.Request.Header = headers
	c.Set(independentCodexRootKey, codexfork.Version)
	return nil
}

func collectNewAPIPolicyRootSessionEvidence(c *gin.Context, info *relaycommon.RelayInfo) newAPIPolicyRootSessionEvidence {
	evidence := newAPIPolicyRootSessionEvidence{}

	if c != nil && c.Request != nil {
		for _, name := range []string{"Session-Id", "Session_id"} {
			for _, value := range c.Request.Header.Values(name) {
				evidence.headerSessions.add(value)
			}
		}
		for _, value := range c.Request.Header.Values("X-Codex-Parent-Thread-Id") {
			evidence.parents.add(value)
		}
		// X-Codex-Forked-From-Thread-Id is a legacy compatibility header, not
		// canonical Codex lineage. Only forked_from_thread_id inside turn/client
		// metadata may affect identity or passive routing.
		for _, value := range c.Request.Header.Values("X-OpenAI-Subagent") {
			evidence.subagents.add(value, false)
		}
		for _, value := range c.Request.Header.Values("Thread-Id") {
			evidence.threads.add(value)
		}
		for _, value := range c.Request.Header.Values("X-Client-Request-Id") {
			evidence.clientRequests.add(value)
		}
		for _, value := range c.Request.Header.Values("X-Codex-Window-Id") {
			evidence.addWindow(value)
		}
		for _, raw := range c.Request.Header.Values("X-Codex-Turn-Metadata") {
			evidence.addTurnMetadata([]byte(raw), strings.TrimSpace(raw) != "")
		}
	}

	raw := newAPIPolicyClientMetadata(info)
	if original := chatClientMetadata(c); original.invalid {
		evidence.metadataBroken = true
	} else if len(original.raw) > 0 && !bytes.Equal(original.raw, raw) {
		evidence.addClientMetadata(original.raw, true, 0)
	}
	if len(raw) > 0 {
		evidence.addClientMetadata(raw, true, 0)
	}
	if strings.HasPrefix(evidence.headerSessions.value, "session-") && evidence.headerSessions.value == evidence.clientRequests.value {
		if session := harnessAffinitySession(c, info); session != "" {
			// pi-ai repeats the affinity ID in the request ID header. No native
			// graph exists here. Keep the exact opaque session, including its prefix.
			evidence.harnessSession = session
			evidence.clientRequests = newAPIPolicySessionEvidence{}
		}
	}
	return evidence
}

func isChatCompletionIngress(c *gin.Context) bool {
	return c != nil && c.Request != nil && c.Request.Method == http.MethodPost &&
		c.Request.URL != nil && c.Request.URL.Path == "/v1/chat/completions"
}

type chatMetadata struct {
	raw        json.RawMessage
	invalid    bool
	standalone bool
}

func chatClientMetadata(c *gin.Context) chatMetadata {
	if !isChatCompletionIngress(c) {
		return chatMetadata{}
	}
	v, _ := c.Get(chatClientMetadataKey)
	metadata, _ := v.(chatMetadata)
	return metadata
}

// The desktop can send a fresh thread on a known session through Chat
// Completions without a parent header. Never repair contradictory carriers,
// explicit lineage, other clients, or a different window on the same thread.
func (e newAPIPolicyRootSessionEvidence) isUnlinkedChatThread(c *gin.Context) bool {
	if !isChatCompletionIngress(c) || !strings.HasPrefix(c.Request.UserAgent(), "Codex Desktop/") ||
		c.GetBool(common2.CodexProtocolCompactionKey) || independentCodexRootVersion(c) != 0 ||
		e.conflict() || e.windowIDs.conflict || e.headerSessions.nonCanonicalUUID ||
		e.threads.nonCanonicalUUID || e.clientRequests.nonCanonicalUUID ||
		e.parents.value != "" || e.forkedFrom.value != "" || e.subagents.present ||
		e.metadataRoots.value != "" || e.threadSources.value != "" || e.requestKinds.value != "" ||
		e.threadSources.conflict || e.requestKinds.conflict || e.turnTriggers.conflict ||
		e.turns != (newAPIPolicyTurnEvidence{}) || e.parentTurns != (newAPIPolicyTurnEvidence{}) ||
		e.rootTurns != (newAPIPolicyTurnEvidence{}) || e.turnTriggers.value != "" {
		return false
	}
	root, rootErr := uuid.Parse(e.headerSessions.value)
	leaf, leafErr := uuid.Parse(e.threads.value)
	if rootErr != nil || leafErr != nil || root.Version() != 7 || leaf.Version() != 7 || root == leaf ||
		root.Variant() != uuid.RFC4122 || leaf.Variant() != uuid.RFC4122 {
		return false
	}
	for _, name := range []string{"X-NewAPI-Conversation-ID", "Conversation-Id", "Conversation_id", "X-Session-ID", "OpenAI-Session-ID"} {
		for _, v := range c.Request.Header.Values(name) {
			if v = strings.TrimSpace(v); v != "" && !strings.EqualFold(v, e.headerSessions.value) {
				return false
			}
		}
	}
	return e.windowIDs.value == e.threads.value+":0" &&
		(e.clientRequests.value == "" || e.clientRequests.value == e.threads.value) &&
		strings.EqualFold(e.headerSessions.value, strings.TrimSpace(c.GetHeader("Session-Id"))) &&
		e.threads.value == strings.ToLower(strings.TrimSpace(c.GetHeader("Thread-Id"))) &&
		e.windowIDs.value == strings.ToLower(strings.TrimSpace(c.GetHeader("X-Codex-Window-Id")))
}

type chatThreadProof struct {
	turn     service.CodexChatMainTurn
	threadID string
	binding  service.CodexRootChannelBinding
}

func confirmedChatThread(c *gin.Context) (chatThreadProof, bool) {
	if !isChatCompletionIngress(c) {
		return chatThreadProof{}, false
	}
	v, _ := c.Get(confirmedChatThreadKey)
	proof, ok := v.(chatThreadProof)
	return proof, ok
}

// ConfirmCodexChatThread is called only after the distributor has rechecked
// a prior successful main turn. Keep the leaf distinct and unprivileged.
func ConfirmCodexChatThread(c *gin.Context, resolution *CodexRootSessionResolution, turn service.CodexChatMainTurn, binding service.CodexRootChannelBinding) {
	if resolution == nil || !resolution.ChatThreadCandidate || !isChatCompletionIngress(c) || turn.RootID != resolution.SessionID {
		return
	}
	c.Set(confirmedChatThreadKey, chatThreadProof{turn: turn, threadID: resolution.ThreadID, binding: binding})
	resolution.RootID = resolution.SessionID
	resolution.IdentityConflict, resolution.Resolved, resolution.Related = false, true, true
	common2.ObserveCodexRequestClassification(c, "", "", "", newAPIPolicyRootSessionResolved, true, "chat_confirmed_root")
}

func resolveNewAPIPolicyRootSessionEvidence(c *gin.Context, evidence newAPIPolicyRootSessionEvidence, currentSessionID string) (string, string) {
	if evidence.conflict() {
		return "", newAPIPolicyRootSessionConflict
	}

	leafID, leafConflict := newAPIPolicyOneLeaf(evidence)
	if leafConflict {
		return "", newAPIPolicyRootSessionConflict
	}
	headerSession := evidence.headerSessions.value
	parentID := evidence.parents.value
	forkedFromID := evidence.forkedFrom.value
	metadataRoot := evidence.metadataRoots.value
	if metadataRoot != "" {
		// A main Codex task may expose its stable identity only inside turn or
		// client metadata. For a child, parent_thread_id names the immediate
		// parent and may be an intermediate subagent; it must never be promoted
		// to the user-visible root.
		if leafID == "" || !validNewAPIPolicyRootSessionUUID(metadataRoot) || !validNewAPIPolicyRootSessionUUID(leafID) || (parentID != "" && !validNewAPIPolicyRootSessionUUID(parentID)) || (forkedFromID != "" && !validNewAPIPolicyRootSessionUUID(forkedFromID)) {
			return "", newAPIPolicyRootSessionConflict
		}
		childGraph := leafID != metadataRoot
		corroboratedChild := parentID != "" || forkedFromID != "" || evidence.subagents.present
		if childGraph && !corroboratedChild {
			return "", newAPIPolicyRootSessionConflict
		}
		if headerSession != "" && headerSession != metadataRoot {
			// Some converted transports put the exact leaf in Session-Id. Accept
			// the metadata root only when the remaining graph proves that the
			// explicit ID is that same leaf.
			if !coherentCodexFork(evidence) && (!corroboratedChild || leafID == "" || headerSession != leafID) {
				return "", newAPIPolicyRootSessionConflict
			}
		}
		return metadataRoot, newAPIPolicyRootSessionResolved
	}
	if headerSession != "" {
		// A legacy lone Session-Id is still a stable identity. Once native graph
		// fields appear, however, it is a proven root only when a leaf is present
		// and the root/leaf relation is coherent. Incomplete upgrade headers stay
		// unavailable so a response.create frame can supply the full graph.
		nativeGraph := leafID != "" || parentID != "" || forkedFromID != "" || evidence.subagents.present
		if !nativeGraph && c != nil && c.Request != nil && websocket.IsWebSocketUpgrade(c.Request) {
			return "", newAPIPolicyRootSessionUnavailable
		}
		if nativeGraph {
			if leafID == "" {
				return "", newAPIPolicyRootSessionUnavailable
			}
			if !validNewAPIPolicyRootSessionUUID(headerSession) || !validNewAPIPolicyRootSessionUUID(leafID) || (parentID != "" && !validNewAPIPolicyRootSessionUUID(parentID)) || (forkedFromID != "" && !validNewAPIPolicyRootSessionUUID(forkedFromID)) {
				return "", newAPIPolicyRootSessionConflict
			}
			if headerSession != leafID && parentID == "" && forkedFromID == "" && !evidence.subagents.present {
				return "", newAPIPolicyRootSessionConflict
			}
		}
		return headerSession, newAPIPolicyRootSessionResolved
	}
	// Once any native graph carrier is present, a higher-priority legacy
	// Conversation-Id must not be mistaken for the Codex root. The exact legacy
	// identity remains available separately as SessionFingerprint.
	if leafID != "" || parentID != "" || forkedFromID != "" || evidence.subagents.present {
		return "", newAPIPolicyRootSessionUnavailable
	}
	if currentSessionID == "" {
		return "", newAPIPolicyRootSessionUnavailable
	}
	if c != nil && c.Request != nil && websocket.IsWebSocketUpgrade(c.Request) {
		return "", newAPIPolicyRootSessionUnavailable
	}
	return currentSessionID, newAPIPolicyRootSessionResolved
}

func (e *newAPIPolicyRootSessionEvidence) conflict() bool {
	return e == nil || e.metadataBroken || e.subagents.broken || e.headerSessions.conflict || e.parents.conflict || e.forkedFrom.conflict || e.metadataRoots.conflict || e.threads.conflict || e.clientRequests.conflict || e.windows.conflict
}

// Only log fixed field categories. Session values and request content must
// never be copied into the administrator classification.
func (e newAPIPolicyRootSessionEvidence) conflictReason() string {
	leaf, mismatch := newAPIPolicyOneLeaf(e)
	switch {
	case e.metadataBroken || e.subagents.broken:
		return "malformed_metadata"
	case e.headerSessions.conflict || e.metadataRoots.conflict:
		return "multiple_sessions"
	case e.parents.conflict || e.forkedFrom.conflict:
		return "multiple_parents"
	case e.threads.conflict || e.clientRequests.conflict || e.windows.conflict || mismatch:
		return "thread_client_window_mismatch"
	case e.headerSessions.value != "" && e.metadataRoots.value != "" && e.headerSessions.value != e.metadataRoots.value:
		return "header_metadata_mismatch"
	case leaf == "":
		return "missing_thread"
	case !validNewAPIPolicyRootSessionUUID(leaf) || e.headerSessions.value != "" && !validNewAPIPolicyRootSessionUUID(e.headerSessions.value) ||
		e.metadataRoots.value != "" && !validNewAPIPolicyRootSessionUUID(e.metadataRoots.value):
		return "invalid_session_or_thread"
	case e.parents.value == "" && e.forkedFrom.value == "" && !e.subagents.present:
		return "missing_parent_evidence"
	default:
		return "invalid_lineage"
	}
}

func (e *newAPIPolicyRootSessionEvidence) addTurnMetadata(raw []byte, present bool) {
	if e == nil || !present {
		return
	}
	if bytes.EqualFold(bytes.TrimSpace(raw), []byte("null")) {
		return
	}
	var metadata newAPIPolicyCodexTurnMetadata
	if !decodeNewAPIPolicyEmbeddedObject(raw, &metadata) {
		e.metadataBroken = true
		return
	}
	e.metadataRoots.add(metadata.SessionID)
	e.threads.add(metadata.ThreadID)
	e.clientRequests.add(metadata.ClientRequestID)
	e.clientRequests.add(metadata.CodexClientRequestID)
	e.clientRequests.add(metadata.UnderscoreClientRequestID)
	e.addWindow(metadata.WindowID)
	e.addWindow(metadata.CodexWindowID)
	e.addWindow(metadata.UnderscoreWindowID)
	e.parents.add(metadata.ParentThreadID)
	e.forkedFrom.add(metadata.ForkedFromThreadID)
	e.turns.add(metadata.TurnID)
	e.parentTurns.add(metadata.ParentTurnID)
	e.rootTurns.add(metadata.RootTurnID)
	e.turnTriggers.add(metadata.TurnTrigger)
	e.parents.add(metadata.CodexParentThreadID)
	e.parents.add(metadata.UnderscoreParentThreadID)
	e.subagents.add(metadata.SubagentKind, true)
	e.subagents.add(metadata.OpenAISubagent, false)
	e.subagents.add(metadata.UnderscoreOpenAISubagent, false)
	e.threadSources.add(metadata.ThreadSource)
	e.requestKinds.add(metadata.RequestKind)
}

func (e *newAPIPolicyRootSessionEvidence) addClientMetadata(raw []byte, present bool, depth int) {
	if e == nil || !present {
		return
	}
	if depth > 3 {
		e.metadataBroken = true
		return
	}
	if bytes.EqualFold(bytes.TrimSpace(raw), []byte("null")) {
		return
	}
	var metadata newAPIPolicyCodexClientMetadata
	if !decodeNewAPIPolicyEmbeddedObject(raw, &metadata) {
		e.metadataBroken = true
		return
	}
	e.metadataRoots.add(metadata.SessionID)
	e.threads.add(metadata.ThreadID)
	e.clientRequests.add(metadata.ClientRequestID)
	e.clientRequests.add(metadata.CodexClientRequestID)
	e.clientRequests.add(metadata.UnderscoreClientRequestID)
	e.addWindow(metadata.WindowID)
	e.addWindow(metadata.CodexWindowID)
	e.addWindow(metadata.UnderscoreWindowID)
	e.parents.add(metadata.ParentThreadID)
	e.forkedFrom.add(metadata.ForkedFromThreadID)
	e.turns.add(metadata.TurnID)
	e.parentTurns.add(metadata.ParentTurnID)
	e.rootTurns.add(metadata.RootTurnID)
	e.turnTriggers.add(metadata.TurnTrigger)
	e.parents.add(metadata.CodexParentThreadID)
	e.parents.add(metadata.UnderscoreParentThreadID)
	e.subagents.add(metadata.SubagentKind, true)
	e.subagents.add(metadata.OpenAISubagent, false)
	e.subagents.add(metadata.UnderscoreOpenAISubagent, false)
	e.threadSources.add(metadata.ThreadSource)
	e.requestKinds.add(metadata.RequestKind)
	if len(bytes.TrimSpace(metadata.CodexTurnMetadata)) > 0 && string(bytes.TrimSpace(metadata.CodexTurnMetadata)) != "null" {
		e.addTurnMetadata(metadata.CodexTurnMetadata, true)
	}
	if len(bytes.TrimSpace(metadata.UnderscoreTurnMetadata)) > 0 && string(bytes.TrimSpace(metadata.UnderscoreTurnMetadata)) != "null" {
		e.addTurnMetadata(metadata.UnderscoreTurnMetadata, true)
	}
	if len(bytes.TrimSpace(metadata.NestedClientMetadata)) > 0 && string(bytes.TrimSpace(metadata.NestedClientMetadata)) != "null" {
		e.addClientMetadata(metadata.NestedClientMetadata, true, depth+1)
	}
}

func newAPIPolicyClientMetadata(info *relaycommon.RelayInfo) []byte {
	if info == nil {
		return nil
	}
	switch request := info.Request.(type) {
	case *dto.OpenAIResponsesRequest:
		if request != nil {
			return request.ClientMetadata
		}
	case *dto.OpenAIResponsesCompactionRequest:
		if request != nil {
			return request.ClientMetadata
		}
	}
	return nil
}

func decodeNewAPIPolicyEmbeddedObject(raw []byte, target any) bool {
	raw = bytes.TrimSpace(raw)
	for depth := 0; depth <= 4; depth++ {
		if len(raw) == 0 || len(raw) > maxNewAPIPolicyEmbeddedMetadataBytes {
			return false
		}
		if raw[0] != '"' {
			return raw[0] == '{' && common2.Unmarshal(raw, target) == nil
		}
		if depth == 4 {
			return false
		}
		var nested string
		if common2.Unmarshal(raw, &nested) != nil {
			return false
		}
		raw = bytes.TrimSpace([]byte(nested))
	}
	return false
}

func validNewAPIPolicyRootSessionUUID(value string) bool {
	_, err := uuid.Parse(strings.TrimSpace(value))
	return err == nil
}

func normalizeNewAPIPolicySubagentKind(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > 64 || strings.ContainsAny(value, "\r\n\x00") {
		return ""
	}
	return value
}

func normalizeNewAPIPolicyRootSessionValue(value string) string {
	value = normalizeNewAPIPolicySessionID(value)
	if value == "" || strings.ContainsRune(value, '\x00') {
		return ""
	}
	if parsed, err := uuid.Parse(value); err == nil {
		return strings.ToLower(parsed.String())
	}
	return value
}

func (e *newAPIPolicyRootSessionEvidence) addWindow(value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	separator := strings.LastIndexByte(value, ':')
	if separator <= 0 || separator == len(value)-1 {
		e.metadataBroken = true
		return
	}
	thread := normalizeNewAPIPolicyRootSessionValue(value[:separator])
	if thread == "" {
		e.metadataBroken = true
		return
	}
	windowNumber, err := strconv.ParseUint(strings.TrimSpace(value[separator+1:]), 10, 64)
	if err != nil {
		e.metadataBroken = true
		return
	}
	e.windows.add(thread)
	e.windowIDs.add(thread + ":" + strconv.FormatUint(windowNumber, 10))
}

func newAPIPolicyOneLeaf(evidence newAPIPolicyRootSessionEvidence) (string, bool) {
	leaf := ""
	for _, candidate := range []string{evidence.threads.value, evidence.clientRequests.value, evidence.windows.value} {
		if candidate == "" {
			continue
		}
		if leaf == "" {
			leaf = candidate
			continue
		}
		if leaf != candidate {
			return "", true
		}
	}
	return leaf, false
}
