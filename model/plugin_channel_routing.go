package model

import (
	"strings"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
)

// PluginRouteAllowed isolates explicitly bound plugin channels on both cached
// and database-backed selection. Other paths retain the existing selector.
func (channel *Channel) PluginRouteAllowed(path, model string) bool {
	if IsResponseFilesPath(path) {
		return SupportsResponseFiles(channel.Type)
	}
	if key, generic := strings.CutPrefix(path, "/v1/tasks/"); generic {
		if key == "" || strings.Contains(key, "/") {
			return false
		}
		return jsplugin.DefaultRegistry.Enabled() && (channel.Type == constant.ChannelTypeTaskPlugin || channel.Type == constant.ChannelTypeNewAPI) && channel.GetSetting().BindsTaskPlugin(key)
	}
	if channel.Type != constant.ChannelTypeTaskPlugin {
		return true
	}
	plugin, ok := jsplugin.DefaultRegistry.Get(channel.GetSetting().TaskPluginKey)
	if !ok {
		return false
	}
	_, matches := plugin.Meta.ChannelRelayRoute(channel.GetOtherSettings().PluginRoutes, path, model)
	if matches {
		return true
	}
	for _, binding := range jsplugin.DefaultRegistry.Generation().LookupEndpointCandidates("POST", path, model) {
		if binding.Plugin.Meta.Key == plugin.Meta.Key {
			return true
		}
	}
	return false
}
