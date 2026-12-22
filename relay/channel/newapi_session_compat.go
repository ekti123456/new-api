package channel

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Harness uses the same opaque affinity string for both headers in pi-ai's
// Responses transport. The second copy is not a Codex thread assertion.
func harnessAffinitySession(c *gin.Context, info *relaycommon.RelayInfo) string {
	if c == nil || c.Request == nil || c.Request.Method != http.MethodPost || c.Request.URL == nil ||
		c.Request.URL.Path != "/v1/responses" || info == nil || c.GetBool(common.CodexProtocolCompactionKey) {
		return ""
	}
	req, ok := info.Request.(*dto.OpenAIResponsesRequest)
	if !ok || req == nil || len(req.ClientMetadata) != 0 || req.PreviousResponseID != "" || len(req.Conversation) != 0 || len(req.ContextManagement) != 0 {
		return ""
	}
	h := c.Request.Header
	ua := strings.ToLower(strings.TrimSpace(c.Request.UserAgent()))
	if len(h.Values("User-Agent")) != 1 || ua != "deepseek-harness" && !strings.HasPrefix(ua, "deepseek-harness/") {
		return ""
	}
	if len(h.Values("Session-Id"))+len(h.Values("Session_id")) != 1 || len(h.Values("X-Client-Request-Id")) != 1 {
		return ""
	}
	session := h.Get("Session-Id")
	if session == "" {
		session = h.Get("Session_id")
	}
	if session != h.Get("X-Client-Request-Id") || !strings.HasPrefix(session, "session-") {
		return ""
	}
	raw := strings.TrimPrefix(session, "session-")
	id, err := uuid.Parse(raw)
	if err != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 || id.String() != raw {
		return ""
	}
	for name := range h {
		name = strings.ToLower(name)
		if strings.HasPrefix(name, "x-codex-") || strings.HasPrefix(name, "x-openai-") {
			return ""
		}
		switch name {
		case "thread-id", "thread_id", "conversation-id", "conversation_id", "x-newapi-conversation-id", "x-session-id", "openai-session-id", "x-session-affinity":
			return ""
		}
	}
	return session
}

// Only the matched, signed Codex2 request gets the legacy single-session
// representation. Leave the inbound headers, prompt cache key and body alone.
func forwardHarnessAffinity(h http.Header, session string) error {
	for _, name := range []string{"Session-Id", "Session_id", "X-Client-Request-Id"} {
		if v := h.Values(name); len(v) > 1 || len(v) == 1 && v[0] != session {
			return fmt.Errorf("session affinity changed before dispatch")
		}
	}
	h.Del("X-Client-Request-Id")
	h.Del("Session_id")
	h.Set("Session-Id", session)
	return nil
}

// A native memory worker has a fresh virtual session and a distinct thread.
// Retain an existing marker lost by the Chat DTO. With no marker the signed
// root remains conflicting: the peer must independently confirm a successful
// extraction and can only give the worker its own isolated scheduling scope.
func prepareChatMemoryIdentity(c *gin.Context, out http.Header, info *relaycommon.RelayInfo, native newAPIPolicyRootSessionResolution, meta *newAPIPolicyMeta) {
	original := chatClientMetadata(c)
	if !original.standalone || original.invalid || native.turnLineageConflict || native.parentTurnID != "" ||
		native.rootTurnID != "" && native.rootTurnID != native.turnID ||
		native.turnTrigger != "" && native.turnTrigger != "memory_consolidation" ||
		native.forkedFromID != "" || meta.WindowGrant != "" || meta.RootAssociation != "" && meta.RootAssociation != "chat_client_metadata" ||
		meta.IndependentRootVersion != 0 || meta.ChannelID <= 0 || meta.TokenID <= 0 || meta.SessionAccounting != "" || meta.PassiveFeature != "" {
		return
	}
	evidence := collectNewAPIPolicyRootSessionEvidence(c, info)
	if evidence.conflict() || evidence.parents.value != "" || evidence.windowIDs.conflict || evidence.turnTriggers.conflict ||
		evidence.threadSources.conflict || evidence.requestKinds.conflict {
		return
	}
	in := c.Request.Header
	if native.state == newAPIPolicyRootSessionResolved && native.subagentKind == "memory_consolidation" &&
		meta.RootAssociation == "chat_client_metadata" && meta.ChatThreadID != "" {
		restoreMemoryChatMarker(in, out, original, native)
		return
	}
	if native.state != newAPIPolicyRootSessionConflict || native.reason != "missing_parent_evidence" ||
		meta.RootAssociation != "" || meta.InstallationID == "" || len(in.Values("User-Agent")) != 1 ||
		!strings.HasPrefix(c.Request.UserAgent(), "Codex Desktop/") || c.GetBool(common.CodexProtocolCompactionKey) {
		return
	}
	if proof := memoryThreadProof(in); proof != "" && proof == memoryThreadProof(out) {
		meta.MemoryThreadProof = proof
	}
}

func restoreMemoryChatMarker(in, out http.Header, original chatMetadata, native newAPIPolicyRootSessionResolution) {
	var md newAPIPolicyCodexClientMetadata
	if !decodeNewAPIPolicyEmbeddedObject(original.raw, &md) {
		return
	}
	// Never manufacture the subagent marker from a source label. All
	// supplied spellings and physical headers must agree.
	marker := ""
	for _, value := range []string{in.Get("X-OpenAI-Subagent"), md.OpenAISubagent, md.UnderscoreOpenAISubagent} {
		if value != "" {
			if value != native.subagentKind {
				return
			}
			marker = value
		}
	}
	if marker == "" || len(in.Values("X-OpenAI-Subagent")) > 1 || len(out.Values("X-OpenAI-Subagent")) > 1 ||
		out.Get("X-OpenAI-Subagent") != "" && out.Get("X-OpenAI-Subagent") != marker {
		return
	}
	out.Set("X-OpenAI-Subagent", marker)
	if len(in.Values("X-Codex-Turn-Metadata")) == 0 && len(out.Values("X-Codex-Turn-Metadata")) == 0 {
		// Some adapters only supply client_metadata. Copy the two validated
		// labels, never the full tool inventory or local workspace metadata.
		out.Set("X-Codex-Turn-Metadata", common.GetJsonString(map[string]string{
			"thread_source": native.threadSource, "request_kind": native.requestKind,
		}))
	}
}

// Wire contract shared by New API and Codex2. Only the signature around this
// digest authenticates it. A digest alone is never evidence of a parent.
func memoryThreadProof(h http.Header) string {
	for _, name := range []string{"Session_id", "Thread_id", "X-Session-Id", "OpenAI-Session-ID", "X-Session-Affinity", "Conversation-Id", "Conversation_id", "X-NewAPI-Conversation-ID", "X-Codex-Parent-Thread-Id", "X-Codex-Forked-From-Thread-Id", "X-Codex-Turn-State", "X-OpenAI-Subagent"} {
		if len(h.Values(name)) != 0 {
			return ""
		}
	}
	for _, name := range []string{"Session-Id", "Thread-Id", "X-Codex-Window-Id", "X-Codex-Turn-Metadata"} {
		if len(h.Values(name)) != 1 {
			return ""
		}
	}
	session, thread := h.Get("Session-Id"), h.Get("Thread-Id")
	if session == thread || h.Get("X-Codex-Window-Id") != thread+":0" {
		return ""
	}
	for _, s := range []string{session, thread} {
		id, err := uuid.Parse(s)
		if err != nil || id.Version() != 7 || id.Variant() != uuid.RFC4122 || id.String() != s {
			return ""
		}
	}
	if v := h.Values("X-Client-Request-Id"); len(v) > 0 && (len(v) != 1 || v[0] != thread) {
		return ""
	}
	if v := h.Values("X-OpenAI-Memgen-Request"); len(v) > 0 && (len(v) != 1 || v[0] != "true") {
		return ""
	}
	turn := strings.TrimSpace(h.Get("X-Codex-Turn-Metadata"))
	if turn == "" || len(turn) > 16384 || strings.IndexByte(turn, 0) >= 0 {
		return ""
	}
	digest := sha256.Sum256([]byte(strings.Join([]string{"memory-thread-v1", session, thread, h.Get("X-Codex-Window-Id"), h.Get("X-Client-Request-Id"), h.Get("X-OpenAI-Memgen-Request"), turn}, "\x00")))
	return hex.EncodeToString(digest[:])
}
