package controller

import (
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	_ "github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestLegacyImageThresholdVisibleToRootWithoutRewritingStoredConfig(t *testing.T) {
	old, err := common.Marshal(request_plugin_setting.GetInstances())
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: string(old)}))
	})
	raw := `[{"id":"rp_f31a55dd","name":"existing","plugin":"image-compress","enabled":true,"config":{"mode":"lossy","quality":79}},{"id":"rp_b5b239aa","name":"manual","plugin":"image-compress","enabled":true,"config":{"minRequestMiB":0}}]`
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: raw}))
	for _, role := range []int{common.RoleRootUser, common.RoleAdminUser} {
		out := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(out)
		c.Set("role", role)
		GetRequestPluginInstances(c)
		data := gjson.GetBytes(out.Body.Bytes(), "data.instances")
		require.Len(t, data.Array(), 2)
		if role == common.RoleRootUser {
			assert.Equal(t, "15", data.Get("0.config.minRequestMiB").Raw)
			assert.Equal(t, "79", data.Get("0.config.quality").Raw)
			assert.Equal(t, "0", data.Get("1.config.minRequestMiB").Raw)
		} else {
			assert.False(t, data.Get("0.config.quality").Exists())
			assert.False(t, data.Get("1.config.minRequestMiB").Exists())
		}
	}
	saved := request_plugin_setting.GetInstances()
	require.Len(t, saved, 2)
	assert.False(t, gjson.GetBytes(saved[0].Config, "minRequestMiB").Exists())
	normalized, err := normalizeRequestPluginInstances(saved)
	require.NoError(t, err)
	assert.Equal(t, "15", gjson.GetBytes(normalized[0].Config, "minRequestMiB").Raw)
	assert.Equal(t, "0", gjson.GetBytes(normalized[1].Config, "minRequestMiB").Raw)
}
