package common

import (
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIPRateLimitDefaultsAndEnvironment(t *testing.T) {
	for _, limit := range []struct {
		key     string
		enabled *atomic.Bool
		count   *int
		seconds *int64
	}{
		{"GLOBAL_WEB_RATE_LIMIT", &GlobalWebRateLimitEnable, &GlobalWebRateLimitNum, &GlobalWebRateLimitDuration},
		{"GLOBAL_API_RATE_LIMIT", &GlobalApiRateLimitEnable, &GlobalApiRateLimitNum, &GlobalApiRateLimitDuration},
		{"CRITICAL_RATE_LIMIT", &CriticalRateLimitEnable, &CriticalRateLimitNum, &CriticalRateLimitDuration},
	} {
		old := limit.enabled.Load()
		count, seconds := *limit.count, *limit.seconds
		t.Cleanup(func() {
			limit.enabled.Store(old)
			*limit.count, *limit.seconds = count, seconds
		})
		t.Setenv(limit.key+"_ENABLE", "")
		t.Setenv(limit.key, "")
		t.Setenv(limit.key+"_DURATION", "")
	}
	initIPRateLimits()
	assert.False(t, GlobalWebRateLimitEnable.Load())
	assert.False(t, GlobalApiRateLimitEnable.Load())
	assert.False(t, CriticalRateLimitEnable.Load())

	t.Setenv("GLOBAL_WEB_RATE_LIMIT_ENABLE", "true")
	t.Setenv("GLOBAL_API_RATE_LIMIT", "-1")
	t.Setenv("CRITICAL_RATE_LIMIT_ENABLE", "1")
	t.Setenv("CRITICAL_RATE_LIMIT", "42")
	t.Setenv("CRITICAL_RATE_LIMIT_DURATION", "0")
	initIPRateLimits()
	assert.True(t, GlobalWebRateLimitEnable.Load())
	assert.False(t, GlobalApiRateLimitEnable.Load())
	assert.True(t, CriticalRateLimitEnable.Load())
	assert.Equal(t, 360, GlobalApiRateLimitNum)
	assert.Equal(t, 42, CriticalRateLimitNum)
	assert.Equal(t, int64(1200), CriticalRateLimitDuration)
}
