package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestIPRateLimitOptionsPersistAndReloadIndependently(t *testing.T) {
	originalDB, previousOptions := DB, common.OptionMap
	t.Cleanup(func() {
		DB, common.OptionMap = originalDB, previousOptions
	})
	for _, flag := range ipRateLimitSwitches {
		old := flag.Swap(false)
		t.Cleanup(func() { flag.Store(old) })
	}
	var err error
	DB, err = gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := DB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, DB.AutoMigrate(&Option{}))
	common.OptionMap = make(map[string]string)

	require.NoError(t, UpdateOption("GlobalAPIRateLimitEnabled", "true"))
	assert.True(t, common.GlobalApiRateLimitEnable.Load())
	assert.False(t, common.GlobalWebRateLimitEnable.Load())
	assert.False(t, common.CriticalRateLimitEnable.Load())
	require.NoError(t, UpdateOption("GlobalWebRateLimitEnabled", "true"))
	require.NoError(t, UpdateOption("CriticalRateLimitEnabled", "false"))
	require.Error(t, UpdateOption("GlobalWebRateLimitEnabled", "invalid"))
	require.Error(t, updateOptionMap("GlobalAPIRateLimitEnabled", ""))
	assert.Equal(t, "true", common.OptionMap["GlobalAPIRateLimitEnabled"])

	// Simulate a restart with opposite environment defaults.
	common.GlobalApiRateLimitEnable.Store(false)
	common.GlobalWebRateLimitEnable.Store(false)
	common.CriticalRateLimitEnable.Store(true)
	common.OptionMap = make(map[string]string)
	require.NoError(t, LoadOptionsFromDatabase())
	assert.True(t, common.GlobalApiRateLimitEnable.Load())
	assert.True(t, common.GlobalWebRateLimitEnable.Load())
	assert.False(t, common.CriticalRateLimitEnable.Load())
	assert.Equal(t, "false", common.OptionMap["CriticalRateLimitEnabled"])

	require.NoError(t, sqlDB.Close())
	require.Error(t, UpdateOption("CriticalRateLimitEnabled", "true"))
	assert.False(t, common.CriticalRateLimitEnable.Load())
	assert.Equal(t, "false", common.OptionMap["CriticalRateLimitEnabled"])
}
