package middleware

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func desktopChatContext(t *testing.T, session, thread string) *gin.Context {
	t.Helper()
	c, _ := codexMainRootContext(42789, 717, 0, session)
	c.Request.URL.Path = "/v1/chat/completions"
	const body = `{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"test"}]}`
	c.Request.Body = io.NopCloser(strings.NewReader(body))
	c.Request.ContentLength = int64(len(body))
	c.Request.Header.Set("User-Agent", "Codex Desktop/0.177.4 (Windows)")
	if thread != session {
		c.Request.Header.Del("X-Codex-Turn-Metadata")
		c.Request.Header.Set("Thread-Id", thread)
		c.Request.Header.Set("X-Client-Request-Id", thread)
		c.Request.Header.Set("X-Codex-Window-Id", thread+":0")
	}
	t.Cleanup(func() { common.CleanupBodyStorage(c) })
	return c
}

func TestDesktopChatThreadFollowsOnlyConfirmedRoot(t *testing.T) {
	for _, backend := range []string{"memory", "redis"} {
		t.Run(backend, func(t *testing.T) {
			channel, key, _ := setupCodexRootDistributorTest(t)
			var advance func(time.Duration)
			if backend == "redis" {
				server, _ := useCodexRecentRootRedisFixture(t, time.Now())
				advance = server.FastForward
			}
			root, leaf := uuid.Must(uuid.NewV7()).String(), uuid.Must(uuid.NewV7()).String()
			withoutProof := func(c *gin.Context) {
				t.Helper()
				Distribute()(c)
				got := relaychannel.ResolveCodexRootSessionForDistribution(c)
				require.True(t, got.IdentityConflict, "%+v", got)
				require.False(t, got.Resolved || got.Related)
				require.False(t, common.GetContextKeyBool(c, constant.ContextKeyCodexRootChannelPinned))
			}
			withoutProof(desktopChatContext(t, root, leaf))
			failed := desktopChatContext(t, root, root)
			failed.Writer.WriteHeader(http.StatusBadRequest)
			Distribute()(failed)
			withoutProof(desktopChatContext(t, root, leaf))
			interrupted := desktopChatContext(t, root, root)
			interrupted.Writer.WriteHeaderNow()
			Distribute()(interrupted)
			withoutProof(desktopChatContext(t, root, leaf))
			main := desktopChatContext(t, root, root)
			main.Set(common.CodexChatTurnCompletedKey, true)
			Distribute()(main)
			require.False(t, main.IsAborted())
			require.Equal(t, channel.Id, common.GetContextKeyInt(main, constant.ContextKeyChannelId))
			for name, mutate := range map[string]func(*gin.Context){
				"user":               func(c *gin.Context) { common.SetContextKey(c, constant.ContextKeyUserId, 42790) },
				"token":              func(c *gin.Context) { common.SetContextKey(c, constant.ContextKeyTokenId, 718) },
				"no token":           func(c *gin.Context) { common.SetContextKey(c, constant.ContextKeyTokenId, 0) },
				"agent":              func(c *gin.Context) { c.Request.Header.Set("User-Agent", "Codex Desktop/other") },
				"responses":          func(c *gin.Context) { c.Request.URL.Path = "/v1/responses" },
				"client":             func(c *gin.Context) { c.Request.Header.Set("X-Client-Request-Id", root) },
				"window":             func(c *gin.Context) { c.Request.Header.Set("X-Codex-Window-Id", leaf+":1") },
				"other session":      func(c *gin.Context) { c.Request.Header.Add("Session_id", leaf) },
				"other conversation": func(c *gin.Context) { c.Request.Header.Set("Conversation-Id", leaf) },
				"malformed turn":     func(c *gin.Context) { c.Request.Header.Set("X-Codex-Turn-Metadata", "[") },
				"user turn":          func(c *gin.Context) { c.Request.Header.Set("X-Codex-Turn-Metadata", `{"thread_source":"user"}`) },
			} {
				t.Run(name, func(t *testing.T) {
					c := desktopChatContext(t, root, leaf)
					mutate(c)
					withoutProof(c)
				})
			}
			withoutProof(desktopChatContext(t, root[:8]+leaf[8:], uuid.Must(uuid.NewV7()).String()))
			binding, found, err := service.LoadCodexRootChannelBinding(42789, root)
			require.NoError(t, err)
			require.True(t, found)
			scope := codexChatMainTurn(main, root, "gpt-5.6-sol")
			wrongModel := scope
			wrongModel.Model = "gpt-other"
			_, found, err = wrongModel.BindingForThread(t.Context(), leaf)
			require.NoError(t, err)
			require.False(t, found)
			other := uuid.Must(uuid.NewV7()).String()
			require.NoError(t, service.StoreCodexRootChannelBinding(42789, other, binding))
			withoutProof(desktopChatContext(t, root, other))
			linked := uuid.Must(uuid.NewV7()).String()
			require.NoError(t, service.StoreCodexThreadRootBinding(42789, linked, other, binding))
			withoutProof(desktopChatContext(t, root, linked))
			denied := desktopChatContext(t, root, leaf)
			common.SetContextKey(denied, constant.ContextKeyTokenModelLimitEnabled, true)
			common.SetContextKey(denied, constant.ContextKeyTokenModelLimit, map[string]bool{"other": true})
			Distribute()(denied)
			require.Equal(t, http.StatusForbidden, denied.Writer.Status())
			if advance != nil {
				advance(4 * time.Minute)
			}
			for i := 0; i < 2; i++ {
				c := desktopChatContext(t, root, leaf)
				if i > 0 {
					c.Request.Header.Del("X-Client-Request-Id")
				}
				Distribute()(c)
				require.False(t, c.IsAborted())
				got := relaychannel.ResolveCodexRootSessionForDistribution(c)
				require.True(t, got.Resolved && got.Related && !got.IdentityConflict, "%+v", got)
				require.Equal(t, root, got.RootID)
				require.Equal(t, leaf, got.ThreadID)
				require.False(t, relaychannel.IsCodexBackgroundRequest(got))
				require.False(t, common.GetContextKeyBool(c, constant.ContextKeyCodexBackgroundDelegated))
				require.True(t, common.GetContextKeyBool(c, constant.ContextKeyCodexRootChannelPinned))
				require.Equal(t, key, common.GetContextKeyString(c, constant.ContextKeyChannelKey))
				require.Empty(t, c.GetHeader("X-Codex-Parent-Thread-Id"))
				require.Empty(t, c.GetHeader("X-OpenAI-Subagent"))
				c.Request.Header.Set("X-Client-Request-Id", root)
				require.True(t, relaychannel.ResolveCodexRootSessionForDistribution(c).IdentityConflict)
			}
			if advance != nil {
				advance(2 * time.Minute)
			} else {
				cleared, err := service.ClearCodexRootChannelBindingIfMatches(42789, root, binding)
				require.NoError(t, err)
				require.True(t, cleared)
			}
			withoutProof(desktopChatContext(t, root, leaf))
		})
	}
}
