package helper

import (
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/convmeta"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/reasoning"
	hostreasoning "github.com/QuantumNous/new-api/setting/reasoning"
)

// ModelModifierEffort is the reasoning effort the modifiers of a model name
// set, as a relay request reads them; "" when they set none or are invalid.
func ModelModifierEffort(modelName string) string {
	parsed, err := parseRequestModelName(modelName, (&relaycommon.RelayInfo{}).ConvOptions())
	if err != nil || !parsed.hasThinking {
		return ""
	}
	return string(reasoning.EffectiveEffort(parsed.intent))
}

func parseRequestModelName(name string, opts *convmeta.Options) (parsedModelModifiers, error) {
	if opts.ShouldPreserveThinkingSuffix(name) {
		return parsedModelModifiers{base: name}, nil
	}
	parsed, err := parseExplicitModelModifiers(name)
	if err != nil {
		return parsedModelModifiers{}, err
	}
	if opts.ShouldPreserveThinkingSuffix(parsed.base) {
		return parsed, nil
	}
	legacyBase, legacyIntent, legacyFound, err := parseHostModelSuffix(parsed.base, opts)
	if err != nil {
		return parsedModelModifiers{}, err
	}
	parsed.base = legacyBase
	if legacyFound && !parsed.hasThinking {
		parsed.intent = legacyIntent
		parsed.hasThinking = true
	}
	return parsed, nil
}

func parseHostModelSuffix(name string, opts *convmeta.Options) (string, reasoning.Intent, bool, error) {
	if name == "" {
		return name, reasoning.Intent{}, false, nil
	}
	return hostreasoning.ParseLegacyModelSuffix(
		name,
		opts.Claude.ThinkingAdapterEnabled,
		opts.Gemini.ThinkingAdapterEnabled,
	)
}
