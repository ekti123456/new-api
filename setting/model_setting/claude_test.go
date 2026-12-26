package model_setting

import (
	"net/http"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/setting/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudeDefaultMaxTokensFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits map[string]int
		want   int
	}{
		{"nil map", nil, 8192},
		{"empty map", map[string]int{}, 8192},
		{"unrelated model", map[string]int{"other": 32}, 8192},
		{"configured default", map[string]int{"default": 1024}, 1024},
		{"zero default", map[string]int{"default": 0}, 0},
		{"model overrides default", map[string]int{"default": 1024, "model": 2048}, 2048},
		{"zero model override", map[string]int{"default": 1024, "model": 0}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := ClaudeSettings{DefaultMaxTokens: tc.limits}
			assert.Equal(t, tc.want, settings.GetDefaultMaxTokens("model"))
		})
	}
}

func registeredClaudeSettings(t *testing.T) *ClaudeSettings {
	t.Helper()
	cfg, ok := config.GlobalConfig.Get("claude").(*ClaudeSettings)
	require.True(t, ok)
	original, err := config.ConfigToMap(cfg)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, config.UpdateConfigFromMap(cfg, original))
	})
	return cfg
}

func TestClaudeSettingsSnapshotDuringReload(t *testing.T) {
	cfg := registeredClaudeSettings(t)
	require.NoError(t, config.UpdateConfigFromMap(cfg, map[string]string{
		"default_max_tokens":       "{}",
		"model_headers_settings":   `{"model":{"X-Test":["first"]}}`,
		"thinking_adapter_enabled": "true",
	}))
	before := GetClaudeSettings()
	limit := before.GetDefaultMaxTokens
	assert.Equal(t, 8192, limit("model"))
	exported, err := config.ConfigToMap(cfg)
	require.NoError(t, err)
	assert.JSONEq(t, "{}", exported["default_max_tokens"], "reading must not change stored settings")

	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"claude.default_max_tokens":       `{"model":0,"default":512}`,
		"claude.model_headers_settings":   `{"model":{"X-Test":["second"]}}`,
		"claude.thinking_adapter_enabled": "false",
	}))
	after := GetClaudeSettings()
	assert.True(t, before.ThinkingAdapterEnabled)
	assert.False(t, after.ThinkingAdapterEnabled)
	assert.Equal(t, 8192, limit("model"), "an in-flight conversion keeps its original limit")
	assert.Equal(t, 0, after.GetDefaultMaxTokens("model"))
	assert.Equal(t, 512, after.GetDefaultMaxTokens("other"))
	h := http.Header{}
	before.WriteHeaders("model", &h)
	assert.Equal(t, "first", h.Get("X-Test"))

	after.DefaultMaxTokens["model"] = 42
	after.HeadersSettings["model"]["X-Test"][0] = "changed"
	current := GetClaudeSettings()
	assert.Equal(t, 0, current.GetDefaultMaxTokens("model"))
	h = http.Header{}
	current.WriteHeaders("model", &h)
	assert.Equal(t, "second", h.Get("X-Test"))
}

func TestClaudeSettingsParallelReadsAndRefresh(t *testing.T) {
	cfg := registeredClaudeSettings(t)
	empty := map[string]string{"default_max_tokens": "{}", "thinking_adapter_enabled": "true"}
	custom := map[string]string{"default_max_tokens": `{"default":256}`, "thinking_adapter_enabled": "false"}
	require.NoError(t, config.UpdateConfigFromMap(cfg, empty))
	start := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			<-start
			for range 16 {
				s := GetClaudeSettings()
				want := 256
				if s.ThinkingAdapterEnabled {
					want = 8192
				}
				assert.Equal(t, want, s.GetDefaultMaxTokens("model"))
			}
		})
	}
	close(start)
	for _, change := range []map[string]string{custom, empty, custom, empty} {
		assert.NoError(t, config.UpdateConfigFromMap(cfg, change))
	}
	readers.Wait()
}

func TestClaudeSettingsWriteHeadersMergesConfiguredValuesIntoSingleHeader(t *testing.T) {
	settings := &ClaudeSettings{
		HeadersSettings: map[string]map[string][]string{
			"claude-3-7-sonnet-20250219-thinking": {
				"anthropic-beta": {
					"token-efficient-tools-2025-02-19",
				},
			},
		},
	}

	headers := http.Header{}
	headers.Set("anthropic-beta", "output-128k-2025-02-19")

	settings.WriteHeaders("claude-3-7-sonnet-20250219-thinking", &headers)

	got := headers.Values("anthropic-beta")
	if len(got) != 1 {
		t.Fatalf("expected a single merged header value, got %v", got)
	}
	expected := "output-128k-2025-02-19,token-efficient-tools-2025-02-19"
	if got[0] != expected {
		t.Fatalf("expected merged header %q, got %q", expected, got[0])
	}
}

func TestClaudeSettingsWriteHeadersDeduplicatesAcrossCommaSeparatedAndRepeatedValues(t *testing.T) {
	settings := &ClaudeSettings{
		HeadersSettings: map[string]map[string][]string{
			"claude-3-7-sonnet-20250219-thinking": {
				"anthropic-beta": {
					"token-efficient-tools-2025-02-19",
					"computer-use-2025-01-24",
				},
			},
		},
	}

	headers := http.Header{}
	headers.Add("anthropic-beta", "output-128k-2025-02-19, token-efficient-tools-2025-02-19")
	headers.Add("anthropic-beta", "token-efficient-tools-2025-02-19")

	settings.WriteHeaders("claude-3-7-sonnet-20250219-thinking", &headers)

	got := headers.Values("anthropic-beta")
	if len(got) != 1 {
		t.Fatalf("expected duplicate values to collapse into one header, got %v", got)
	}
	expected := "output-128k-2025-02-19,token-efficient-tools-2025-02-19,computer-use-2025-01-24"
	if got[0] != expected {
		t.Fatalf("expected deduplicated merged header %q, got %q", expected, got[0])
	}
}

func TestValidateClaudeDefaultMaxTokens(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantErr string
	}{
		{name: "positive default", value: `{"default": 8192}`},
		{name: "zero allowed", value: `{"default": 0}`},
		{name: "zero model override allowed", value: `{"default": 8192, "claude-test": 0}`},
		{name: "empty map allowed", value: `{}`},
		{name: "negative default rejected", value: `{"default": -1}`, wantErr: `negative Claude default max_tokens -1 for "default"`},
		{name: "negative model override rejected", value: `{"default": 8192, "claude-test": -5}`, wantErr: `negative Claude default max_tokens -5 for "claude-test"`},
		{name: "non-integer rejected", value: `{"default": "high"}`, wantErr: "JSON map of model to integer"},
		{name: "null rejected", value: `null`, wantErr: "JSON map of model to integer"},
		{name: "malformed rejected", value: `{`, wantErr: "JSON map of model to integer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateClaudeDefaultMaxTokens(tt.value)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}
