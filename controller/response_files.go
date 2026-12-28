package controller

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/internal/responsefiles"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func replyFileError(c *gin.Context, issue *responsefiles.Error) {
	kind := "invalid_request_error"
	if issue.Status >= 500 {
		kind = "server_error"
	}
	c.JSON(issue.Status, gin.H{"error": gin.H{"type": kind, "message": issue.Message, "code": issue.Code}})
}

// RelayResponseFiles uses a normal authenticated channel selection but does
// not reserve generation tokens. Only the Responses inference is billable.
func RelayResponseFiles(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	info := relaycommon.GenRelayInfoOpenAI(c, nil)
	info.RelayFormat = types.RelayFormatOpenAIResponses
	info.InitChannelMeta(c)
	project := common.GetContextKeyString(c, constant.ContextKeyResponseFileProject)
	if info.UserId <= 0 || info.TokenId <= 0 || info.ChannelId <= 0 || project == "" || !model.SupportsResponseFiles(info.ChannelType) {
		replyFileError(c, responsefiles.Unavailable())
		return
	}
	var upload *responsefiles.Upload
	var existing *model.ResponseFile
	id := c.Param("id")
	if c.Request.Method == http.MethodDelete {
		existing, _ = common.GetContextKeyType[*model.ResponseFile](c, constant.ContextKeyResponseFile)
		if existing == nil || existing.FileHash != responsefiles.Digest(id) || existing.ProjectHash != project {
			replyFileError(c, responsefiles.NotFound())
			return
		}
	} else {
		u, err := responsefiles.ParseUpload(c.Writer, c.Request)
		if err != nil {
			problem := responsefiles.Invalid(err.Error())
			if err == responsefiles.ErrTooLarge {
				problem.Status = http.StatusRequestEntityTooLarge
			}
			replyFileError(c, problem)
			return
		}
		upload = u
		defer upload.Close()
	}
	base := strings.TrimRight(info.ChannelBaseUrl, "/")
	httpClient, err := service.GetHttpClientWithProxySettings(info.ChannelSetting.Proxy, info.ChannelSetting)
	if err != nil || info.ApiKey == "" || base == "" {
		replyFileError(c, responsefiles.Unavailable())
		return
	}
	headers := make(http.Header)
	adaptor := &openai.Adaptor{}
	if err = adaptor.SetupRequestHeader(c, &headers, info); err != nil {
		replyFileError(c, responsefiles.Unavailable())
		return
	}
	client := responsefiles.Client{HTTP: common.RequestTraffic(c).MeteredClient(httpClient), URL: relaycommon.GetFullRequestURL(base, "/v1/files", info.ChannelType), Header: headers,
		Prepare: func(r *http.Request) error {
			return channel.PrepareResponseFileRequest(c, r, info)
		},
	}
	result, issue := client.Do(c.Request.Context(), upload, id)
	if issue != nil {
		replyFileError(c, issue)
		return
	}
	// Finish or compensate a completed upstream upload after a disconnect.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 10*time.Second)
	defer cancel()
	if existing != nil {
		if err = existing.Forget(ctx); err != nil {
			replyFileError(c, responsefiles.Unavailable())
			return
		}
	} else {
		file := model.ResponseFile{FileHash: responsefiles.Digest(result.ID), TokenID: info.TokenId, UserID: info.UserId, ChannelID: info.ChannelId, KeyIndex: common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex), ProjectHash: project, ExpiresAt: result.ExpiresAt}
		saved, saveErr := file.Register(ctx)
		if saveErr != nil || !saved {
			if saveErr != nil {
				_, _ = client.Do(ctx, nil, result.ID)
			}
			replyFileError(c, responsefiles.Unavailable())
			return
		}
	}
	c.Data(http.StatusOK, "application/json", result.Body)
}
