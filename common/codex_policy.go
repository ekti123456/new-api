package common

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
)

const CodexPolicyOption = "Codex2APIPolicySecret"

type CodexPolicyDeviceEnforcement struct {
	Enabled bool   `json:"enabled"`
	Source  string `json:"source"`
}

type codexPolicyDeviceSnapshot struct {
	raw    string
	config CodexPolicyDeviceEnforcement
	err    error
}

var codexPolicyDeviceConfig atomic.Pointer[codexPolicyDeviceSnapshot]

// Read the same saved option used to create penalties. Parse only on change;
// request authentication must not decode the (secret-bearing) settings blob.
// Keep the persisted switch and environment name for upgrades. Only device
// penalties participate in enforcement.
func ReadCodexPolicyDeviceEnforcement() (CodexPolicyDeviceEnforcement, error) {
	OptionMapRWMutex.RLock()
	raw, saved := OptionMap[CodexPolicyOption]
	OptionMapRWMutex.RUnlock()
	if !saved {
		value := strings.TrimSpace(os.Getenv("CODEX2API_POLICY_IP_BLOCK_ENABLED"))
		if value == "" {
			value = "false"
		}
		enabled, err := strconv.ParseBool(value)
		return CodexPolicyDeviceEnforcement{Enabled: enabled, Source: "environment"}, err
	}
	if cached := codexPolicyDeviceConfig.Load(); cached != nil && cached.raw == raw {
		return cached.config, cached.err
	}
	var settings struct {
		DeviceBlockEnabled bool `json:"ip_block_enabled"`
	}
	snapshot := &codexPolicyDeviceSnapshot{raw: raw, config: CodexPolicyDeviceEnforcement{Source: "database"}}
	if err := UnmarshalJsonStr(raw, &settings); err != nil {
		snapshot.err = errors.New("invalid saved device enforcement settings")
	} else {
		snapshot.config.Enabled = settings.DeviceBlockEnabled
	}
	codexPolicyDeviceConfig.Store(snapshot)
	return snapshot.config, snapshot.err
}
