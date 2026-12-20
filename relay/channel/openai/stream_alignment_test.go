package openai

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/QuantumNous/new-api/constant"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type closingChatWriter struct {
	gin.ResponseWriter
	stopOn string
}

func (w *closingChatWriter) WriteString(v string) (int, error) {
	if strings.Contains(v, w.stopOn) {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.WriteString(v)
}
func (w *closingChatWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.stopOn) {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.Write(p)
}

func TestConvertedChatTerminalWriteVerifiedSeparatelyFromUsage(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 20
	t.Cleanup(func() { constant.StreamingTimeout = old })
	const head = "data: " + `{"type":"response.created","response":{"id":"r","model":"gpt-test","status":"in_progress"}}` + "\n\ndata: " + `{"type":"response.output_text.delta","delta":"test"}` + "\n\n"
	for _, tc := range []struct {
		name, stop, want string
		pending          bool
	}{
		{"normal", "", "flushed", false},
		{"final sentinel", "[DONE]", "failed", false},
		{"usage frame", `"prompt_tokens"`, "failed", false},
		{"unverified receipt", "[DONE]", "failed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			final := `{"type":"response.done","response":{"id":"r","status":"completed","usage":{"input_tokens":100,"output_tokens":5,"total_tokens":105,"input_tokens_details":{"cached_tokens":90}}}}`
			if tc.pending {
				final = `{"type":"response.done","response":{"id":"r","status":"completed"}}`
			}
			c, rec, resp, info := newResponsesChatTestContext(t, head+"data: "+final+"\n\n", true)
			if tc.stop != "" {
				c.Writer = &closingChatWriter{c.Writer, tc.stop}
			}
			u, failure := OaiResponsesToChatStreamHandler(c, info, resp)
			require.Nil(t, failure)
			require.NotNil(t, u)
			require.Equal(t, tc.want, info.StreamStatus.DeliverySnapshot().TerminalWrite)
			require.Equal(t, "response.completed", info.StreamStatus.DeliverySnapshot().TerminalEvent)
			require.Equal(t, tc.pending, info.UsagePendingReview)
			if tc.pending {
				require.Zero(t, u.TotalTokens)
			} else {
				require.Equal(t, 105, u.TotalTokens)
				require.Equal(t, 90, u.PromptTokensDetails.CachedTokens)
			}
			if tc.stop != "" {
				require.NotContains(t, rec.Body.String(), "[DONE]")
			}
		})
	}
}

func TestResponsesResetAfterCompleteKeepsFlushedReceipt(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 10
	t.Cleanup(func() { constant.StreamingTimeout = old })
	const completed = `data: {"type":"response.completed","response":{"id":"resp","status":"completed","usage":{"input_tokens":18,"output_tokens":2,"total_tokens":20}}}` + "\n\n"
	c, rec, resp, info := newResponsesChatTestContext(t, "", true)
	info.RelayFormat = types.RelayFormatOpenAIResponses
	resp.ProtoMajor = 2
	resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(completed), iotest.ErrReader(errors.New("stream error: stream ID 1; INTERNAL_ERROR; received from peer"))))
	usage, err := OaiResponsesStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.Equal(t, 20, usage.TotalTokens)
	require.Equal(t, "flushed", info.StreamStatus.DeliverySnapshot().TerminalWrite)
	require.True(t, info.StreamStatus.IsNormalEnd(), info.StreamStatus.Summary())
	require.False(t, info.StreamStatus.HasErrors())
	require.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.completed"))
	require.NotContains(t, rec.Body.String(), "event: response.failed")
}

func TestResponsesWireTailAcrossEventFormats(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 10
	t.Cleanup(func() { constant.StreamingTimeout = old })
	const usage = `"usage":{"input_tokens":20,"output_tokens":3,"total_tokens":23,"input_tokens_details":{"cached_tokens":12}}`
	const details = `"response":{"id":"resp_one","status":"completed",` + usage + `}`
	const prepared = `data: {"type":"response.created","response":{"id":"resp_one"}}` + "\r\n\r\n"
	const multi = "event: response.completed\r\ndata: {\"response\":{\r\ndata: \"id\":\"resp_one\", \"status\":\"completed\",\r\ndata: " + usage + "\r\ndata: }}\r\n\r\n"
	for _, tc := range []struct{ name, tail string }{
		{"named multiline", multi},
		{"named single", "event: response.completed\ndata: {" + details + "}\n\n"},
		{"legacy alias", `data: {"type":"response.done",` + details + "}\n\n"},
		{"last line without newline", `data: {"type":"response.completed",` + details + "}"},
		{"no separator between complete objects", `data: {"type":"response.output_text.delta","delta":"ok"}` + "\n" + `data: {"type":"response.completed",` + details + "}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec, resp, info := newResponsesChatTestContext(t, prepared+tc.tail, true)
			resp.Body = io.NopCloser(iotest.OneByteReader(resp.Body))
			info.RelayFormat = types.RelayFormatOpenAIResponses
			u, e := OaiResponsesStreamHandler(c, info, resp)
			require.Nil(t, e)
			require.NotNil(t, u)
			require.Equal(t, 23, u.TotalTokens)
			require.Equal(t, 12, u.PromptTokensDetails.CachedTokens)
			require.False(t, info.UsagePendingReview)
			require.False(t, info.StreamStatus.HasErrors())
			require.Equal(t, "flushed", info.StreamStatus.DeliverySnapshot().TerminalWrite)
			out := rec.Body.String()
			require.Equal(t, 1, strings.Count(out, "event: response.completed\n"), out)
			require.NotContains(t, out, "response.done")
			require.NotContains(t, out, "response.failed")
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, "data: ") {
					require.True(t, gjson.Valid(strings.TrimPrefix(line, "data: ")), line)
				}
			}
		})
	}
	t.Run("buffered conversion sees final usage", func(t *testing.T) {
		c, _, resp, info := newResponsesChatTestContext(t, prepared+multi, false)
		u, e := OaiResponsesToChatBufferedStreamHandler(c, info, resp)
		require.Nil(t, e)
		require.Equal(t, 23, u.TotalTokens)
		require.Equal(t, 12, u.PromptTokensDetails.CachedTokens)
	})
}

func TestFailedOrCanceledAliasCannotBecomeCompleted(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 10
	t.Cleanup(func() { constant.StreamingTimeout = old })
	for _, tc := range []struct{ name, tail, want string }{
		{"failure", `data: {"type":"response.done","response":{"status":"failed","error":{"code":"bad","type":"server_error","message":"unavailable"}}}`, "response.failed"},
		{"canceled", `data: {"type":"response.done","response":{"status":"canceled"}}`, "response.canceled"},
		{"cancelled", `data: {"type":"response.done","response":{"status":"cancelled"}}`, "response.cancelled"},
		{"incomplete", `data: {"type":"response.done","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`, "response.incomplete"},
		{"explicit error overrides success", "event: error\n" + `data: {"type":"response.completed","response":{"status":"completed"}}`, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec, resp, info := newResponsesChatTestContext(t, tc.tail+"\n\n", true)
			info.RelayFormat = types.RelayFormatOpenAIResponses
			info.SetEstimatePromptTokens(100)
			u, e := OaiResponsesStreamHandler(c, info, resp)
			require.Nil(t, e)
			require.NotNil(t, u)
			require.True(t, info.UsagePendingReview)
			require.Zero(t, u.TotalTokens)
			require.Equal(t, tc.want, info.StreamStatus.DeliverySnapshot().TerminalEvent)
			require.NotContains(t, rec.Body.String(), "event: response.completed")
			require.NotContains(t, rec.Body.String(), "event: response.done")
		})
	}
}

func TestChatDoneMustBeExactWithOrWithoutPrefix(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 10
	t.Cleanup(func() { constant.StreamingTimeout = old })
	const finish = `data: {"id":"c","choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":16,"completion_tokens":2,"total_tokens":18}}` + "\n\n"
	for _, tc := range []struct {
		tail string
		ok   bool
	}{{"[DONE]", true}, {"data:[DONE]", true}, {"data: [DONE] trailing", false}, {"data: [DONE]{}", false}} {
		t.Run(tc.tail, func(t *testing.T) {
			c, rec, resp, info := newResponsesChatTestContext(t, finish+tc.tail+"\r\n\r\n", true)
			info.RelayMode = relayconstant.RelayModeChatCompletions
			info.ChannelType = constant.ChannelTypeOpenAI
			u, e := OaiStreamHandler(c, info, resp)
			require.Nil(t, e)
			require.Equal(t, 18, u.TotalTokens)
			require.Equal(t, tc.ok, info.StreamStatus.CompletedChatTurn(), rec.Body.String())
			require.Equal(t, tc.ok, strings.Contains(rec.Body.String(), "data: [DONE]"))
		})
	}
}
