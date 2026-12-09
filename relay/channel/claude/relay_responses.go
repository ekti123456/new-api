package claude

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// ClaudeResponsesStreamHandler uses the same usage accumulator as the native
// Messages path. Only an upstream message_stop permits a successful terminal.
func ClaudeResponsesStreamHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)
	id := helper.GetResponseID(c)
	state, err := relayconvert.NewResponseStreamState(types.RelayFormatClaude, types.RelayFormatOpenAIResponses, relayconvert.ResponseStreamOptions{ID: id, Model: info.UpstreamModelName})
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeBadResponse)
	}
	tracked := &ClaudeResponseInfo{ResponseId: id, Model: info.UpstreamModelName, Created: common.GetTimestamp(), Usage: &dto.Usage{}}
	var failure *types.NewAPIError
	var stopped bool
	emit := func(results []relayconvert.ResponseResult) error {
		for _, result := range results {
			event, ok := result.Value.(relayconvert.ChatToResponsesStreamEvent)
			if !ok {
				return fmt.Errorf("unexpected Responses event %T", result.Value)
			}
			data, err := common.Marshal(event.Payload)
			if err != nil {
				return err
			}
			if err := helper.ResponseChunkData(c, dto.ResponsesStreamResponse{Type: event.Type}, string(data)); err != nil {
				return err
			}
			if event.Type == "response.completed" {
				info.StreamStatus.ObserveTerminal(event.Type, "completed", "")
				info.StreamStatus.RecordTerminalWrite(nil)
			}
		}
		return nil
	}
	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {
		var event dto.ClaudeResponse
		if err := common.UnmarshalJsonStr(data, &event); err != nil {
			failure = types.NewError(err, types.ErrorCodeBadResponseBody)
			sr.Stop(err)
			return
		}
		if problem := event.GetClaudeError(); problem != nil && problem.Type != "" {
			failure = types.WithClaudeError(*problem, http.StatusBadGateway)
			sr.Stop(failure)
			return
		}
		if event.StopReason != "" {
			maybeMarkClaudeRefusal(c, event.StopReason)
		}
		if event.Delta != nil && event.Delta.StopReason != nil {
			maybeMarkClaudeRefusal(c, *event.Delta.StopReason)
		}
		FormatClaudeResponseInfo(&event, nil, tracked)
		countClaudeStreamBillableTools(c, info, &event)
		if event.Type == "message_stop" {
			stopped = true
		}
		results, err := relayconvert.ConvertStreamResponseChunk(c, info, state, &event)
		if err == nil {
			err = emit(results)
		}
		if err != nil {
			failure = types.NewError(err, types.ErrorCodeBadResponse)
			sr.Stop(err)
		}
	})
	HandleStreamFinalResponse(c, info, tracked)
	if failure == nil && !stopped {
		failure = types.NewErrorWithStatusCode(errors.New("upstream Messages stream ended before message_stop"), types.ErrorCodeBadResponse, http.StatusBadGateway)
	}
	if failure == nil {
		usage := buildOpenAIStyleUsageFromClaudeUsage(tracked.Usage)
		state.SetUsage(&usage)
		results, err := relayconvert.FinalizeStreamResponse(c, info, state)
		if err == nil {
			err = emit(results)
		}
		if err != nil {
			failure = types.NewError(err, types.ErrorCodeBadResponse)
		}
	}
	if failure != nil {
		if !c.Writer.Written() {
			return nil, failure
		}
		info.StreamStatus.ObserveTerminal("response.failed", "failed", "")
		info.StreamStatus.RecordError(failure.Error())
		info.StreamStatus.RecordTerminalWrite(helper.WriteCommittedStreamError(c, types.RelayFormatOpenAIResponses, failure))
	}
	return tracked.Usage, nil
}
