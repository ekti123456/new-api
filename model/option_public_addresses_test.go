package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestPublicAddressesSaveAndReload(t *testing.T) {
	oldDB, oldOptions, oldSite := DB, common.OptionMap, system_setting.ServerAddress
	t.Cleanup(func() {
		DB, common.OptionMap, system_setting.ServerAddress = oldDB, oldOptions, oldSite
	})
	var err error
	DB, err = gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := DB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, DB.AutoMigrate(&Option{}))
	common.OptionMap = make(map[string]string)
	const site = "https://site.example.org"
	const endpoint = "https://models.example.org:8443/proxy"
	require.NoError(t, UpdateOptionsBulk(map[string]string{
		"ServerAddress":   " " + site + "/// ",
		"ModelAPIAddress": endpoint + "/v1/",
	}))
	assert.Equal(t, site, system_setting.ServerAddress)
	assert.Equal(t, endpoint, common.OptionMap["ModelAPIAddress"])

	for _, invalid := range []string{
		"ftp://example.org", "https://user:password@example.org", "https://example.org?token=x",
		"https://example.org/#test", "https://:123", "https://example.org:99999",
		"https://example.org/v1/v1", "https://example.org/path/v1/chat/completions",
		"https://example.org/v1beta/models/gemini:generateContent", "https://example.org/../proxy",
	} {
		require.Error(t, UpdateOptionsBulk(map[string]string{
			"ServerAddress": "https://changed.example.org", "ModelAPIAddress": invalid,
		}), invalid)
	}
	require.Error(t, UpdateOption("ServerAddress", "https://evil.test@site.example.org"))
	require.Error(t, UpdateOption("ModelAPIAddress", endpoint+"/v1/responses"))
	assert.Equal(t, site, system_setting.ServerAddress)
	assert.Equal(t, endpoint, common.OptionMap["ModelAPIAddress"])

	common.OptionMap = make(map[string]string)
	system_setting.ServerAddress = ""
	require.NoError(t, LoadOptionsFromDatabase())
	assert.Equal(t, site, system_setting.ServerAddress)
	assert.Equal(t, site, common.OptionMap["ServerAddress"])
	assert.Equal(t, endpoint, common.OptionMap["ModelAPIAddress"])
	require.NoError(t, UpdateOption("ModelAPIAddress", ""))
	assert.Empty(t, common.OptionMap["ModelAPIAddress"])
	assert.Equal(t, site, system_setting.ServerAddress)
	require.NoError(t, sqlDB.Close())
	require.Error(t, UpdateOption("ServerAddress", "https://new.example.org"))
	assert.Equal(t, site, system_setting.ServerAddress)
}
