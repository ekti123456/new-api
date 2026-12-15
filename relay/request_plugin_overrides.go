package relay

import (
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

// Plugins see the converted payload before channel overrides, and egress
// checks see the final bytes. With no plugin instances both hooks are no-ops.
func applyRelayRequestOverrides(c *gin.Context, info *relaycommon.RelayInfo, body []byte) ([]byte, *types.NewAPIError) {
	body, apiErr := requestplugin.OutboundWithImageScope(c, info, body, relaychannel.Codex2ImageScope)
	if apiErr != nil {
		return nil, apiErr
	}
	if len(info.ParamOverride) > 0 {
		patched, err := relaycommon.ApplyParamOverrideWithRelayInfo(body, info)
		if err != nil {
			return nil, newAPIErrorFromParamOverride(err)
		}
		body = patched
	}
	if apiErr = requestplugin.Egress(c, info, body); apiErr != nil {
		return nil, apiErr
	}
	return body, nil
}
