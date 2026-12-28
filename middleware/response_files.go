package middleware

import (
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/internal/responsefiles"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// Select the original project before affinity or random channel selection.
// Revalidate model and group permissions on each request, even after a restart.
func responseFileChannel(c *gin.Context, request *ModelRequest) (*model.Channel, string, *responsefiles.Error) {
	refs := request.files
	if model.IsResponseFilesPath(c.Request.URL.Path) && c.Request.Method == http.MethodDelete {
		id := c.Param("id")
		if !responsefiles.ValidID(id) {
			return nil, "", responsefiles.NotFound()
		}
		refs = []responsefiles.Reference{{Hash: responsefiles.Digest(id), Video: true}}
	}
	if len(refs) == 0 {
		return nil, "", nil
	}
	files, err := model.FindResponseFiles(c.Request.Context(), responsefiles.Hashes(refs))
	if err != nil {
		return nil, "", responsefiles.Unavailable()
	}
	var pinned *model.ResponseFile
	now := time.Now().Unix()
	userID := common.GetContextKeyInt(c, constant.ContextKeyUserId)
	tokenID := common.GetContextKeyInt(c, constant.ContextKeyTokenId)
	for _, ref := range refs {
		file := files[ref.Hash]
		if file == nil && !ref.Video {
			continue
		}
		if file == nil || !ref.Video || file.UserID != userID || file.TokenID != tokenID || file.ExpiresAt > 0 && file.ExpiresAt <= now {
			return nil, "", responsefiles.NotFound()
		}
		if pinned != nil && (file.ChannelID != pinned.ChannelID || file.KeyIndex != pinned.KeyIndex || file.ProjectHash != pinned.ProjectHash) {
			return nil, "", responsefiles.Invalid("Video files belong to different upstream projects")
		}
		pinned = file
	}
	if pinned == nil {
		return nil, "", nil
	}
	channel, err := model.CacheGetChannel(pinned.ChannelID)
	if err != nil || channel == nil || !model.SupportsResponseFiles(channel.Type) || channel.Status != common.ChannelStatusEnabled {
		return nil, "", responsefiles.Unavailable()
	}
	group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	groups := []string{group}
	if group == "auto" {
		groups = service.GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	}
	for _, allowed := range groups {
		if model.IsChannelEnabledForGroupModel(allowed, request.Model, channel.Id) {
			if group == "auto" {
				common.SetContextKey(c, constant.ContextKeyAutoGroup, allowed)
			}
			common.SetContextKey(c, constant.ContextKeyResponseFile, pinned)
			return channel, allowed, nil
		}
	}
	return nil, "", responsefiles.Unavailable()
}

// Header overrides and multi-key rotation must not move a file to another
// project. Resolve the same configured OpenAI request headers as for upload.
func checkFileChannel(c *gin.Context, ch *model.Channel, key string, index int, pinned bool) (string, int, bool, *types.NewAPIError) {
	file, _ := common.GetContextKeyType[*model.ResponseFile](c, constant.ContextKeyResponseFile)
	if file == nil {
		return key, index, pinned, nil
	}
	current, err := ch.GetEnabledKeyAt(file.KeyIndex)
	if err != nil || file.ChannelID != ch.Id || pinned && (key != current || index != file.KeyIndex) || file.ProjectHash != fileProjectHash(ch, current) {
		return "", 0, false, types.NewErrorWithStatusCode(responsefiles.Unavailable(), types.ErrorCodeAccessDenied, http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
	}
	return current, file.KeyIndex, true, nil
}

func fileProjectHash(ch *model.Channel, key string) string {
	var org, override string
	if ch.OpenAIOrganization != nil {
		org = *ch.OpenAIOrganization
	}
	if ch.HeaderOverride != nil {
		override = *ch.HeaderOverride
	}
	return responsefiles.Digest(strings.Join([]string{strings.TrimRight(ch.GetBaseURL(), "/"), key, org, override}, "\x00"))
}
