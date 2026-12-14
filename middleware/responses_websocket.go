package middleware

import (
	"errors"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

type ResponsesWSConnectionPin struct {
	ChannelID int
	Key       string
	KeyIndex  int
}

// ResponsesWSChannelAllowed applies the same rule during distribution and
// connection reuse. Only this frame's verified Codex destination may serve a
// delegated background model that is absent from the ordinary model list.
func ResponsesWSChannelAllowed(c *gin.Context, channel *model.Channel, group, modelName, key string) bool {
	if c == nil || channel == nil || group == "" || modelName == "" {
		return false
	}
	if !common.GetContextKeyBool(c, constant.ContextKeyCodexBackgroundDelegated) {
		return model.IsChannelEnabledForGroupModel(group, modelName, channel.Id)
	}
	value, _ := c.Get(codexFallbackChannelKeyContextKey)
	authorized, ok := value.(codexFallbackChannelKey)
	return ok && authorized.channelID == channel.Id && authorized.key == key && key != "" &&
		slices.Contains(channel.GetGroups(), group) &&
		(!channel.UARoutingOnly || service.IsUserAgentRoutingChannelConfigured(c, group, channel.Id)) &&
		relaychannel.IsCodex2APIPolicyDestination(channel.GetBaseURL(), key)
}

func responsesWSChannelPin(c *gin.Context, modelName string) (*model.Channel, string, error) {
	value, _ := c.Get("responses_websocket_pin")
	pin, _ := value.(ResponsesWSConnectionPin)
	if pin.ChannelID == 0 {
		return nil, "", nil
	}
	channel, err := model.CacheGetChannel(pin.ChannelID)
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled || !channel.SupportsResponsesWebSocket(modelName) {
		return nil, "", errors.New("Responses WebSocket channel is no longer available; reconnect required")
	}
	key, keyErr := channel.GetEnabledKeyAt(pin.KeyIndex)
	if keyErr != nil || key != pin.Key {
		return nil, "", errors.New("upstream credential changed; reconnect required")
	}
	if channel.UARoutingOnly != common.GetContextKeyBool(c, constant.ContextKeyChannelAffinityUserAgentRouted) {
		return nil, "", errors.New("the connection channel is no longer allowed by routing policy")
	}
	group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	groups := []string{group}
	if group == "auto" {
		groups = service.GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	}
	for _, allowed := range groups {
		if ResponsesWSChannelAllowed(c, channel, allowed, modelName, key) {
			if group == "auto" {
				common.SetContextKey(c, constant.ContextKeyAutoGroup, allowed)
			}
			return channel, allowed, nil
		}
	}
	return nil, "", errors.New("the connection channel is no longer allowed for this group and model")
}
