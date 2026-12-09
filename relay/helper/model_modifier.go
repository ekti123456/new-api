package helper

import (
	"fmt"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/reasoning"
	"github.com/QuantumNous/new-api/relaykit/types"
	"math"
	"strconv"
	"strings"
)

type parsedModelModifiers struct {
	base           string
	hasSyntax      bool
	intent         reasoning.Intent
	hasThinking    bool
	temperature    *float64
	topP           *float64
	hasTemperature bool
	hasTopP        bool
	diagnostics    []types.ConversionDiagnostic
}

func parseExplicitModelModifiers(modelName string) (parsedModelModifiers, error) {
	spec := reasoning.ParseModelModifiers(modelName)
	parsed := parsedModelModifiers{base: spec.Base, hasSyntax: spec.HasModifiers()}
	last := make(map[string]int, len(spec.Modifiers))

	for index, modifier := range spec.Modifiers {
		if _, duplicate := last[modifier.Key]; duplicate {
			parsed.diagnostics = append(parsed.diagnostics, modelModifierDiagnostic(
				"duplicate_model_modifier",
				modifier.Key,
				fmt.Sprintf("model modifier %q is repeated; the rightmost value is used", modifier.Key),
			))
		}
		last[modifier.Key] = index
	}

	for index, modifier := range spec.Modifiers {
		if last[modifier.Key] != index {
			continue
		}
		switch modifier.Key {
		case "thinking":
			intent, ok := reasoning.ParseThinkingModifier(modifier.Value)
			if !ok {
				return parsedModelModifiers{}, modelModifierClientError(
					fmt.Sprintf("invalid thinking modifier value %q", modifier.Value),
				)
			}
			if parsed.hasThinking && intent.Mode != reasoning.ModeDisabled && intent.BudgetTokens == nil {
				parsed.intent.Mode = intent.Mode
				parsed.intent.Source = reasoning.SourceSuffix
			} else if parsed.hasThinking && intent.Mode != reasoning.ModeDisabled {
				parsed.intent.Mode = intent.Mode
				parsed.intent.BudgetTokens = intent.BudgetTokens
				parsed.intent.BudgetSource = intent.BudgetSource
				parsed.intent.Source = reasoning.SourceSuffix
			} else {
				parsed.intent = intent
			}
			parsed.hasThinking = true
		case "effort":
			effort, err := reasoning.ParseEffort(modifier.Value)
			if err != nil || effort == "" {
				return parsedModelModifiers{}, modelModifierClientError(
					fmt.Sprintf("invalid effort modifier value %q: must be one of none/low/medium/high/xhigh/max", modifier.Value),
				)
			}
			if effort == reasoning.EffortNone {
				parsed.intent = reasoning.Intent{Mode: reasoning.ModeDisabled, Effort: reasoning.EffortNone, Source: reasoning.SourceSuffix}
			} else {
				if parsed.intent.Mode == reasoning.ModeUnset || parsed.intent.Mode == reasoning.ModeDisabled {
					parsed.intent.Mode = reasoning.ModeEnabled
				}
				parsed.intent.Effort = effort
				parsed.intent.Source = reasoning.SourceSuffix
			}
			parsed.hasThinking = true
		case "temperature":
			value, ok := parseFiniteFloat(modifier.Value)
			if !ok {
				return parsedModelModifiers{}, modelModifierClientError(
					fmt.Sprintf("invalid temperature modifier value %q: must be a finite number", modifier.Value),
				)
			}
			parsed.temperature = &value
			parsed.hasTemperature = true
		case "topp":
			value, ok := parseFiniteFloat(modifier.Value)
			if !ok {
				return parsedModelModifiers{}, modelModifierClientError(
					fmt.Sprintf("invalid topp modifier value %q: must be a finite number", modifier.Value),
				)
			}
			parsed.topP = &value
			parsed.hasTopP = true
		default:
			return parsedModelModifiers{}, modelModifierClientError(
				fmt.Sprintf("unsupported model modifier %q", modifier.Key),
			)
		}
	}

	return parsed, nil
}

func modelModifierDiagnostic(code string, key string, message string) types.ConversionDiagnostic {
	return types.ConversionDiagnostic{
		Code:     code,
		Path:     "model.@" + key,
		Message:  message,
		Severity: types.ConversionDiagnosticWarning,
	}
}

func modelModifierClientError(message string) error {
	return fmt.Errorf("%s. %s", message, modelModifierExemptionHint)
}

func parseFiniteFloat(raw string) (float64, bool) {
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

const modelModifierExemptionHint = `If this segment is part of the real model name, add the model to the "Models that skip thinking suffix processing" setting (re: regex entries are supported)`
