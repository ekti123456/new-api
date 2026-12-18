package common

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
)

const CodexPolicyOption = "Codex2APIPolicySecret"
const DefaultNewUserReviewDays int32 = 7

type CodexPolicyDeviceEnforcement struct {
	Enabled bool   `json:"enabled"`
	Source  string `json:"source"`
}

type codexPolicySnapshot struct {
	raw        string
	config     CodexPolicyDeviceEnforcement
	reviewDays int32
	err        error
}

var savedCodexPolicy atomic.Pointer[codexPolicySnapshot]

// Parse the secret-bearing option only when it changes. Authentication and
// the user list read the same review duration without decoding any bindings.
func readCodexPolicySnapshot() *codexPolicySnapshot {
	OptionMapRWMutex.RLock()
	raw, saved := OptionMap[CodexPolicyOption]
	OptionMapRWMutex.RUnlock()
	if !saved {
		return nil
	}
	if cached := savedCodexPolicy.Load(); cached != nil && cached.raw == raw {
		return cached
	}
	var settings struct {
		DeviceBlockEnabled bool   `json:"ip_block_enabled"`
		NewUserReviewDays  *int32 `json:"new_user_review_days"`
	}
	snapshot := &codexPolicySnapshot{raw: raw, config: CodexPolicyDeviceEnforcement{Source: "database"}, reviewDays: DefaultNewUserReviewDays}
	if err := UnmarshalJsonStr(raw, &settings); err != nil {
		snapshot.err = errors.New("invalid saved device enforcement settings")
	} else {
		snapshot.config.Enabled = settings.DeviceBlockEnabled
		if settings.NewUserReviewDays != nil && *settings.NewUserReviewDays >= 0 {
			snapshot.reviewDays = *settings.NewUserReviewDays
		}
	}
	savedCodexPolicy.Store(snapshot)
	return snapshot
}

func NewUserReviewDays() int32 {
	if saved := readCodexPolicySnapshot(); saved != nil {
		return saved.reviewDays
	}
	return DefaultNewUserReviewDays
}

func ReadCodexPolicyDeviceEnforcement() (CodexPolicyDeviceEnforcement, error) {
	if saved := readCodexPolicySnapshot(); saved != nil {
		return saved.config, saved.err
	}
	value := strings.TrimSpace(os.Getenv("CODEX2API_POLICY_IP_BLOCK_ENABLED"))
	if value == "" {
		value = "false"
	}
	enabled, err := strconv.ParseBool(value)
	return CodexPolicyDeviceEnforcement{Enabled: enabled, Source: "environment"}, err
}
