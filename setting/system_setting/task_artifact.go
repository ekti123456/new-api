package system_setting

import (
	"fmt"
	"github.com/QuantumNous/new-api/common"
)

// LoadTaskArtifactAccessLimits reads startup configuration. Invalid and
// non-positive values safely fall back to the documented defaults.
func LoadTaskArtifactAccessLimits() TaskArtifactAccessLimits {
	return TaskArtifactAccessLimits{
		InvalidRatePerMinute: positiveTaskArtifactLimit(
			TaskArtifactInvalidRateLimitEnv,
			DefaultTaskArtifactInvalidRateLimitPerMinute,
		),
		GlobalConcurrency: positiveTaskArtifactLimit(
			TaskArtifactGlobalLimitEnv,
			DefaultTaskArtifactGlobalConcurrency,
		),
		IPConcurrency: positiveTaskArtifactLimit(
			TaskArtifactIPLimitEnv,
			DefaultTaskArtifactIPConcurrency,
		),
		ObjectConcurrency: positiveTaskArtifactLimit(
			TaskArtifactObjectLimitEnv,
			DefaultTaskArtifactObjectConcurrency,
		),
	}
}

type TaskArtifactAccessLimits struct {
	InvalidRatePerMinute int
	GlobalConcurrency    int
	IPConcurrency        int
	ObjectConcurrency    int
}

func positiveTaskArtifactLimit(env string, defaultValue int) int {
	value := common.GetEnvOrDefault(env, defaultValue)
	if value <= 0 {
		common.SysError(fmt.Sprintf("%s must be positive; using default", env))
		return defaultValue
	}
	return value
}

const TaskArtifactInvalidRateLimitEnv = "TASK_ARTIFACT_INVALID_RATE_LIMIT_PER_MINUTE"

const DefaultTaskArtifactInvalidRateLimitPerMinute = 60

const TaskArtifactGlobalLimitEnv = "TASK_ARTIFACT_GLOBAL_CONCURRENCY"

const DefaultTaskArtifactGlobalConcurrency = 128

const TaskArtifactIPLimitEnv = "TASK_ARTIFACT_IP_CONCURRENCY"

const DefaultTaskArtifactIPConcurrency = 64

const TaskArtifactObjectLimitEnv = "TASK_ARTIFACT_OBJECT_CONCURRENCY"

const DefaultTaskArtifactObjectConcurrency = 16
