package perf_metrics_setting

import (
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/setting/config"
	"github.com/stretchr/testify/require"
)

func TestStreamMetricSettingsSnapshotDuringRefresh(t *testing.T) {
	old := GetSetting()
	t.Cleanup(func() { perfMetricsSetting = old })
	cfg := config.GlobalConfig.Get("perf_metrics_setting")
	require.NoError(t, config.UpdateConfigFromMap(cfg, map[string]string{"user_anomaly_monitored_groups": `["one"]`}))
	first := GetSetting()
	require.NoError(t, config.UpdateConfigFromMap(cfg, map[string]string{"user_anomaly_monitored_groups": `["two"]`}))
	require.Equal(t, []string{"one"}, first.UserAnomalyMonitoredGroups, "previous rollups must retain their group list")
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		for range 100 {
			_ = GetSetting()
			_ = GetBucketSeconds()
			_ = GetUserAnomalyMonitoredGroups()
			_ = IsUserErrorRateLockEnabled()
			_ = GetUserErrorRateThreshold()
		}
	}()
	for range 50 {
		require.NoError(t, config.UpdateConfigFromMap(cfg, map[string]string{"bucket_time": "hour", "enabled": "true", "user_anomaly_monitored_groups": `["one"]`}))
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.bucket_time": "minute", "perf_metrics_setting.user_anomaly_monitored_groups": `["two"]`}))
	}
	done.Wait()
	require.EqualValues(t, 60, GetBucketSeconds())
}
