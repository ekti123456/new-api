package helper

import (
	"encoding/json"
	"errors"
	"fmt"
	host "github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"strings"

	"github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
)

func ModelMappedHelper(c *gin.Context, info *common.RelayInfo, request dto.Request) error {
	if info.ChannelMeta == nil {
		info.ChannelMeta = &common.ChannelMeta{}
	}

	isResponsesCompact := info.RelayMode == relayconstant.RelayModeResponsesCompact
	originModelName := info.OriginModelName
	mappingModelName := originModelName
	if isResponsesCompact && strings.HasSuffix(originModelName, ratio_setting.CompactModelSuffix) {
		mappingModelName = strings.TrimSuffix(originModelName, ratio_setting.CompactModelSuffix)
	}

	// map model name
	modelMapping := c.GetString("model_mapping")
	if modelMapping != "" && modelMapping != "{}" {
		modelMap := make(map[string]string)
		err := json.Unmarshal([]byte(modelMapping), &modelMap)
		if err != nil {
			return fmt.Errorf("unmarshal_model_mapping_failed")
		}

		// 支持链式模型重定向，最终使用链尾的模型
		currentModel := mappingModelName
		visitedModels := map[string]bool{
			currentModel: true,
		}
		for {
			if mappedModel, exists := modelMap[currentModel]; exists && mappedModel != "" {
				// 模型重定向循环检测，避免无限循环
				if visitedModels[mappedModel] {
					if mappedModel == currentModel {
						if currentModel == info.OriginModelName {
							info.IsModelMapped = false
							return nil
						} else {
							info.IsModelMapped = true
							break
						}
					}
					return errors.New("model_mapping_contains_cycle")
				}
				visitedModels[mappedModel] = true
				currentModel = mappedModel
				info.IsModelMapped = true
			} else {
				break
			}
		}
		if info.IsModelMapped {
			info.UpstreamModelName = currentModel
		}
	}

	if isResponsesCompact {
		finalUpstreamModelName := mappingModelName
		if info.IsModelMapped && info.UpstreamModelName != "" {
			finalUpstreamModelName = info.UpstreamModelName
		}
		info.UpstreamModelName = finalUpstreamModelName
		info.OriginModelName = ratio_setting.WithCompactModelSuffix(finalUpstreamModelName)
	}
	if request != nil {
		request.SetModelName(info.UpstreamModelName)
		effect, apiErr := requestplugin.Request(c, info, ModelModifierEffort(info.OriginModelName))
		if apiErr != nil {
			return apiErr
		}
		if effect != nil {
			switch req := request.(type) {
			case *dto.GeneralOpenAIRequest:
				req.ReasoningEffort = effect.Effort
			case *dto.OpenAIResponsesRequest:
				if req.Reasoning == nil {
					req.Reasoning = &dto.Reasoning{}
				}
				req.Reasoning.Effort = effect.Effort
			case *dto.ClaudeRequest:
				var cfg map[string]json.RawMessage
				if len(req.OutputConfig) > 0 {
					if err := host.Unmarshal(req.OutputConfig, &cfg); err != nil {
						return err
					}
				}
				if cfg == nil {
					cfg = make(map[string]json.RawMessage)
				}
				if effect.Effort == "none" {
					req.Thinking = &dto.Thinking{Type: "disabled"}
					delete(cfg, "effort")
				} else {
					req.Thinking = &dto.Thinking{Type: "adaptive"}
					value, err := host.Marshal(effect.Effort)
					if err != nil {
						return err
					}
					cfg["effort"] = value
				}
				encoded, err := host.Marshal(cfg)
				if err != nil {
					return err
				}
				req.OutputConfig = encoded
			case *dto.GeminiChatRequest:
				if req.GenerationConfig.ThinkingConfig == nil {
					req.GenerationConfig.ThinkingConfig = &dto.GeminiThinkingConfig{}
				}
				cfg := req.GenerationConfig.ThinkingConfig
				if effect.Effort == "none" {
					zero := 0
					cfg.ThinkingBudget = &zero
					cfg.ThinkingLevel = ""
				} else {
					cfg.ThinkingBudget = nil
					cfg.ThinkingLevel = effect.Effort
				}
			}
		}
	}
	return nil
}
