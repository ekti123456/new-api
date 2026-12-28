package middleware

import (
	"errors"
	"fmt"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/internal/responsefiles"
	"github.com/QuantumNous/new-api/model"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/mediainput"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

type ModelRequest struct {
	Model string `json:"model"`
	Group string `json:"group,omitempty"`
	files []responsefiles.Reference
}

func Distribute() func(c *gin.Context) {
	return func(c *gin.Context) {
		if rejection := service.CheckUserAgentVersionPolicy(c.Request.UserAgent()); rejection != nil {
			messageKey := i18n.MsgClientVersionTooOld
			if rejection.CurrentVersion == "" {
				messageKey = i18n.MsgClientVersionMissing
			}
			abortWithOpenAiMessage(c, http.StatusBadRequest, i18n.T(c, messageKey, map[string]any{"Client": rejection.Family, "Current": rejection.CurrentVersion, "Minimum": rejection.MinimumVersion}), types.ErrorCode("client_version_unsupported"))
			return
		}
		var channel *model.Channel
		channelId, ok := common.GetContextKey(c, constant.ContextKeyTokenSpecificChannelId)
		modelRequest, shouldSelectChannel, err := getModelRequest(c)
		if err != nil {
			if abortInterruptedAdmission(c, "distribution") {
				return
			}
			abortWithOpenAiMessage(c, http.StatusBadRequest, i18n.T(c, i18n.MsgDistributorInvalidRequest, map[string]any{"Error": err.Error()}))
			return
		}
		usingGroup := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
		filesRequest := model.IsResponseFilesPath(c.Request.URL.Path)
		var rootSession relaychannel.CodexRootSessionResolution
		if !filesRequest {
			rootSession = relaychannel.ResolveCodexRootSessionForDistribution(c)
		}
		if flow := common.RequestTraffic(c); flow != nil && rootSession.Resolved && rootSession.SessionID != "" {
			flow.SetSession(flow.UserID, c.GetInt("token_id"), rootSession.SessionID)
		}
		if err := restoreSideChatOwner(c, &rootSession); err != nil {
			logCodexPassiveRouteFailure(c, "side_chat", modelRequest.Model, rootSession, err)
			abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
			return
		}
		backgroundForward := relaychannel.IsCodexBackgroundRequest(rootSession)
		// Keep the established user-fork treatment for unknown future desktop
		// labels; a root/leaf-equal fork is not a background account lookup.
		if rootSession.IndependentRoot || rootSession.ForkedFromID != "" &&
			strings.EqualFold(rootSession.RootID, rootSession.ThreadID) &&
			rootSession.SubagentKind == "" && !isKnownCodexInternalThreadSource(rootSession.ThreadSource) {
			backgroundForward = false
		}
		service.PrepareUserAgentRoutingMode(c, usingGroup)
		var rootChannel *model.Channel
		var rootSelectedGroup string
		var rootBindingFound bool
		backgroundAuthorized := false
		if backgroundForward {
			candidate, group, key, index, found, routeErr := loadCodexBackgroundChannel(c, usingGroup, modelRequest.Model)
			if routeErr != nil {
				abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
				return
			}
			if found {
				rootChannel, rootSelectedGroup, backgroundAuthorized = candidate, group, true
				c.Set(codexFallbackChannelKeyContextKey, codexFallbackChannelKey{channelID: candidate.Id, key: key, index: index, fingerprint: codexRootChannelKeyFingerprint(key)})
				if usingGroup == "auto" {
					common.SetContextKey(c, constant.ContextKeyAutoGroup, group)
				}
			}
		}
		common.SetContextKey(c, constant.ContextKeyCodexBackgroundDelegated, backgroundAuthorized)
		// Ordinary user conversations retain channel/key affinity. Background
		// requests carry their original graph to Codex2API without consulting,
		// waiting for, or rewriting a local main-session/turn/prefix binding.
		if !backgroundForward && !filesRequest {
			var rootErr error
			rootSession, rootErr = resolveCodexUserRootRoute(c, rootSession)
			if rootErr != nil {
				logCodexPassiveRouteFailure(c, "resolve", modelRequest.Model, rootSession, rootErr)
				abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
				return
			}
			if rootSession.ChatThreadCandidate {
				rootChannel, rootSelectedGroup, rootBindingFound, rootErr = prepareCodexChatThreadRoute(c, &rootSession, modelRequest.Model, usingGroup)
			} else {
				rootChannel, rootSelectedGroup, rootBindingFound, rootErr = prepareCodexRootChannelRoute(c, rootSession, modelRequest.Model, usingGroup)
			}
			if rootErr != nil {
				// A stale root channel may be disabled, out of quota, fail the current
				// model/group/UA filter, or have an invalidated key. Only an ordinary
				// fresh user root may discard that binding and re-enter normal channel
				// selection. Related/passive/explicit lineage requests must remain
				// strict because their upstream state is tied to the original route.
				if codexRootBindingFallbackAllowed(c, rootSession, rootBindingFound, rootErr) {
					cleared, clearErr := clearInvalidCodexRootBindingForFreshRequest(c, rootSession)
					if clearErr != nil {
						logCodexPassiveRouteFailure(c, "clear", modelRequest.Model, rootSession, clearErr)
					} else if cleared {
						rootChannel = nil
						rootSelectedGroup = ""
						rootBindingFound = false
						rootErr = nil
					} else {
						// The binding changed between preparation and the CAS delete. A
						// single re-read lets a concurrently published valid route win;
						// if it is still invalid, keep the fail-closed behavior below.
						rootChannel, rootSelectedGroup, rootBindingFound, rootErr = prepareCodexRootChannelRoute(c, rootSession, modelRequest.Model, usingGroup)
					}
				}
				if rootErr != nil {
					logCodexPassiveRouteFailure(c, "prepare", modelRequest.Model, rootSession, rootErr)
					if errors.Is(rootErr, errCodexRootModelUnavailable) {
						c.Header("X-Should-Retry", "false")
						abortWithOpenAiMessage(c, http.StatusBadRequest, "当前对话无法继续使用所选模型。请选择其他可用模型继续当前任务；如需使用所选模型，请新建对话后重试。", types.ErrorCode("session_model_unavailable"))
						return
					}
					abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
					return
				}
			}
		}
		if dest, group, problem := responseFileChannel(c, modelRequest); problem != nil {
			abortWithOpenAiMessage(c, problem.Status, problem.Message, types.ErrorCode(problem.Code))
			return
		} else if dest != nil {
			if rootChannel != nil && rootChannel.Id != dest.Id {
				abortWithOpenAiMessage(c, http.StatusConflict, "File project differs from conversation project", types.ErrorCodeAccessDenied)
				return
			}
			rootChannel, rootSelectedGroup, rootBindingFound = dest, group, true
		}
		if pinned, group, pinErr := responsesWSChannelPin(c, modelRequest.Model); pinErr != nil {
			abortWithOpenAiMessage(c, http.StatusForbidden, pinErr.Error(), types.ErrorCodeAccessDenied)
			return
		} else if pinned != nil {
			if rootChannel != nil && rootChannel.Id != pinned.Id {
				abortWithOpenAiMessage(c, http.StatusConflict, "root channel changed; reconnect required", types.ErrorCodeAccessDenied)
				return
			}
			rootChannel, rootSelectedGroup = pinned, group
		}

		if ok {
			id, err := strconv.Atoi(channelId.(string))
			if err != nil {
				abortWithOpenAiMessage(c, http.StatusBadRequest, i18n.T(c, i18n.MsgDistributorInvalidChannelId))
				return
			}
			channel, err = model.GetChannelById(id, true)
			if err != nil {
				abortWithOpenAiMessage(c, http.StatusBadRequest, i18n.T(c, i18n.MsgDistributorInvalidChannelId))
				return
			}
			if channel.Status != common.ChannelStatusEnabled {
				abortWithOpenAiMessage(c, http.StatusForbidden, i18n.T(c, i18n.MsgDistributorChannelDisabled))
				return
			}
			if rootBindingFound {
				if rootChannel == nil || channel.Id != rootChannel.Id {
					abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
					return
				}
				channel = rootChannel
			}
		} else {
			// Select a channel for the user
			// check token model mapping
			modelLimitEnable := common.GetContextKeyBool(c, constant.ContextKeyTokenModelLimitEnabled)
			if modelLimitEnable && !backgroundAuthorized {
				s, ok := common.GetContextKey(c, constant.ContextKeyTokenModelLimit)
				if !ok {
					// token model limit is empty, all models are not allowed
					abortWithOpenAiMessage(c, http.StatusForbidden, i18n.T(c, i18n.MsgDistributorTokenNoModelAccess))
					return
				}
				var tokenModelLimit map[string]bool
				tokenModelLimit, ok = s.(map[string]bool)
				if !ok {
					tokenModelLimit = map[string]bool{}
				}
				matchName := ratio_setting.FormatMatchingModelName(modelRequest.Model) // match gpts & thinking-*
				if _, ok := tokenModelLimit[matchName]; !ok {
					abortWithOpenAiMessage(c, http.StatusForbidden, i18n.T(c, i18n.MsgDistributorTokenModelForbidden, map[string]any{"Model": modelRequest.Model}))
					return
				}
			}

			if shouldSelectChannel {
				if modelRequest.Model == "" {
					abortWithOpenAiMessage(c, http.StatusBadRequest, i18n.T(c, i18n.MsgDistributorModelNameRequired))
					return
				}
				var selectGroup string
				usingGroup := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
				// check path is /pg/chat/completions
				if strings.HasPrefix(c.Request.URL.Path, "/pg/chat/completions") {
					playgroundRequest := &dto.PlayGroundRequest{}
					err = common.UnmarshalBodyReusable(c, playgroundRequest)
					if err != nil {
						abortWithOpenAiMessage(c, http.StatusBadRequest, i18n.T(c, i18n.MsgDistributorInvalidPlayground, map[string]any{"Error": err.Error()}))
						return
					}
					if playgroundRequest.Group != "" {
						if !service.GroupInUserUsableGroups(usingGroup, playgroundRequest.Group) && playgroundRequest.Group != usingGroup {
							abortWithOpenAiMessage(c, http.StatusForbidden, i18n.T(c, i18n.MsgDistributorGroupAccessDenied))
							return
						}
						usingGroup = playgroundRequest.Group
						common.SetContextKey(c, constant.ContextKeyUsingGroup, usingGroup)
					}
				}
				if rootChannel != nil {
					channel = rootChannel
					selectGroup = rootSelectedGroup
				}

				if channel == nil {
					if routedChannelID, found := service.GetPreferredChannelByUserAgentRouting(c, modelRequest.Model, usingGroup); found {
						preferred, preferredErr := model.CacheGetChannel(routedChannelID)
						if preferredErr != nil || preferred == nil || preferred.Status != common.ChannelStatusEnabled || !preferred.UARoutingOnly ||
							!channelSupportsRequestPath(preferred, c.Request.URL.Path, modelRequest.Model) {
							abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
							return
						}
						if usingGroup == "auto" {
							userGroup := common.GetContextKeyString(c, constant.ContextKeyUserGroup)
							for _, g := range service.GetRequestAutoGroups(c, userGroup) {
								if model.IsChannelEnabledForGroupModel(g, modelRequest.Model, preferred.Id) {
									selectGroup = g
									common.SetContextKey(c, constant.ContextKeyAutoGroup, g)
									channel = preferred
									break
								}
							}
						} else if model.IsChannelEnabledForGroupModel(usingGroup, modelRequest.Model, preferred.Id) {
							selectGroup = usingGroup
							channel = preferred
						}
						if channel == nil {
							abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
							return
						}
					}
				}

				if channel == nil && service.RequiresConfiguredAffinityPool(c) {
					abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
					return
				}

				if channel == nil {
					if preferredChannelID, found := service.GetPreferredChannelByAffinity(c, modelRequest.Model, usingGroup); found {
						affinityUsable := false
						preferred, err := model.CacheGetChannel(preferredChannelID)
						if err == nil && preferred != nil && preferred.Status == common.ChannelStatusEnabled &&
							preferred.UARoutingOnly == common.GetContextKeyBool(c, constant.ContextKeyChannelAffinityUserAgentRouted) &&
							channelSupportsRequestPath(preferred, c.Request.URL.Path, modelRequest.Model) {
							if usingGroup == "auto" {
								userGroup := common.GetContextKeyString(c, constant.ContextKeyUserGroup)
								for _, g := range service.GetRequestAutoGroups(c, userGroup) {
									if model.IsChannelEnabledForGroupModel(g, modelRequest.Model, preferred.Id) {
										selectGroup = g
										common.SetContextKey(c, constant.ContextKeyAutoGroup, g)
										channel = preferred
										affinityUsable = true
										service.MarkChannelAffinityUsed(c, g, preferred.Id)
										break
									}
								}
							} else if model.IsChannelEnabledForGroupModel(usingGroup, modelRequest.Model, preferred.Id) {
								channel = preferred
								selectGroup = usingGroup
								affinityUsable = true
								service.MarkChannelAffinityUsed(c, usingGroup, preferred.Id)
							}
						}
						if !affinityUsable && !service.ShouldKeepChannelAffinityOnChannelDisabled() {
							service.ClearCurrentChannelAffinityCache(c)
						}
					}
				}

				if channel == nil && service.RequiresConfiguredAffinityPool(c) {
					abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
					return
				}

				if channel == nil {
					channel, selectGroup, err = service.CacheGetRandomSatisfiedChannel(&service.RetryParam{
						Ctx:         c,
						ModelName:   modelRequest.Model,
						TokenGroup:  usingGroup,
						RequestPath: c.Request.URL.Path,
						Retry:       common.GetPointer(0),
					})
					if err != nil {
						showGroup := usingGroup
						if usingGroup == "auto" {
							showGroup = fmt.Sprintf("auto(%s)", selectGroup)
						}
						message := i18n.T(c, i18n.MsgDistributorGetChannelFailed, map[string]any{"Group": showGroup, "Model": modelRequest.Model, "Error": err.Error()})
						// 如果错误，但是渠道不为空，说明是数据库一致性问题
						//if channel != nil {
						//	common.SysError(fmt.Sprintf("渠道不存在：%d", channel.Id))
						//	message = "数据库一致性已被破坏，请联系管理员"
						//}
						abortWithOpenAiMessage(c, http.StatusServiceUnavailable, message, types.ErrorCodeModelNotFound)
						return
					}
					if channel == nil {
						abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
						return
					}
				}
			}
		}
		if channel != nil && channel.UARoutingOnly != common.GetContextKeyBool(c, constant.ContextKeyChannelAffinityUserAgentRouted) {
			abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": common.GetContextKeyString(c, constant.ContextKeyUsingGroup), "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
			return
		}
		if c.GetBool("responses_websocket") {
			value, _ := c.Get("responses_websocket_pin")
			pin, _ := value.(ResponsesWSConnectionPin)
			if channel == nil || !channel.SupportsResponsesWebSocket(modelRequest.Model) || pin.ChannelID != 0 && channel.Id != pin.ChannelID {
				abortWithOpenAiMessage(c, http.StatusBadRequest, "Responses WebSocket is unavailable on the selected channel", types.ErrorCode("responses_websocket_disabled"))
				return
			}
		}

		common.SetContextKey(c, constant.ContextKeyRequestStartTime, time.Now())
		if channel != nil {
			if setupErr := SetupContextForSelectedChannel(c, channel, modelRequest.Model); setupErr != nil {
				if setupErr.GetErrorCode() == mediainput.DisabledCode || setupErr.GetErrorCode() == types.ErrorCodeReadRequestBodyFailed {
					abortWithOpenAiMessage(c, setupErr.StatusCode, setupErr.Error(), setupErr.GetErrorCode())
					return
				}
				abortWithOpenAiMessage(c, http.StatusServiceUnavailable, setupErr.Error(), types.ErrorCodeModelNotFound)
				return
			}
			if !backgroundForward && !filesRequest {
				bindingChanged, bindingClaimed, bindingErr := claimProvisionalCodexRootChannelBinding(c, rootSession, modelRequest.Model)
				if bindingErr != nil {
					logCodexPassiveRouteFailure(c, "root_claim", modelRequest.Model, rootSession, bindingErr)
					abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
					return
				}
				if bindingClaimed && bindingChanged {
					winnerErr := errors.New("another request claimed a different Codex root channel binding")
					logCodexPassiveRouteFailure(c, "root_claim", modelRequest.Model, rootSession, winnerErr)
					abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
					return
				}
				turnClaim, turnBindingErr := claimProvisionalCodexTurnRootBinding(c, rootSession)
				if turnBindingErr != nil {
					logCodexPassiveRouteFailure(c, "turn_claim", modelRequest.Model, rootSession, turnBindingErr)
					abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
					return
				}
				_, threadBindingErr := claimProvisionalCodexThreadRootBinding(c, rootSession)
				if threadBindingErr != nil {
					rollbackProvisionalCodexLineageClaims(modelRequest.Model, "thread_claim", turnClaim)
					logCodexPassiveRouteFailure(c, "thread_claim", modelRequest.Model, rootSession, threadBindingErr)
					abortWithOpenAiMessage(c, http.StatusServiceUnavailable, i18n.T(c, i18n.MsgDistributorNoAvailableChannel, map[string]any{"Group": usingGroup, "Model": modelRequest.Model}), types.ErrorCodeModelNotFound)
					return
				}
			}
		}
		c.Next()
		if channel != nil && c.Writer != nil && c.Writer.Status() < http.StatusBadRequest {
			service.RecordChannelAffinity(c, channel.Id)
			if !backgroundForward && !filesRequest {
				recordCodexRootChannelBinding(c, rootSession, modelRequest.Model)
				recordCodexTurnRootBinding(c, rootSession, modelRequest.Model)
				recordCodexThreadRootBinding(c, rootSession, modelRequest.Model)
			}
		}
	}
}

// channelSupportsRequestPath reports whether a channel can serve the request path.
// Only Advanced Custom (type 58) channels are path-checked; all other channel types
// always pass. A type-58 channel is usable only when one of its routes matches.
func channelSupportsRequestPath(channel *model.Channel, requestPath string, requestModel string) bool {
	if channel == nil || !channel.PluginRouteAllowed(requestPath, requestModel) {
		return false
	}
	if channel.Type != constant.ChannelTypeAdvancedCustom {
		return true
	}
	config := channel.GetOtherSettings().AdvancedCustom
	return config != nil && config.SupportsPathForModel(requestPath, requestModel)
}

// getModelFromRequest 从请求中读取模型信息
// 根据 Content-Type 自动处理：
// - application/json
// - application/x-www-form-urlencoded
// - multipart/form-data
func getModelFromRequest(c *gin.Context) (*ModelRequest, error) {
	if strings.HasPrefix(c.Request.Header.Get("Content-Type"), "application/json") {
		modelRequest, err := getModelFromJSONBody(c)
		if err != nil {
			return nil, errors.New(i18n.T(c, i18n.MsgDistributorInvalidRequest, map[string]any{"Error": err.Error()}))
		}
		return modelRequest, nil
	}

	var modelRequest ModelRequest
	err := common.UnmarshalBodyReusable(c, &modelRequest)
	if err != nil {
		return nil, errors.New(i18n.T(c, i18n.MsgDistributorInvalidRequest, map[string]any{"Error": err.Error()}))
	}
	return &modelRequest, nil
}

func getModelFromJSONBody(c *gin.Context) (*ModelRequest, error) {
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return nil, err
	}
	requestBody, err := storage.Bytes()
	if err != nil {
		return nil, err
	}
	if !gjson.ValidBytes(requestBody) {
		return nil, errors.New("invalid JSON request body")
	}

	values := gjson.GetManyBytes(requestBody, "model", "group")
	model, err := getJSONStringValue(values[0], "model")
	if err != nil {
		return nil, err
	}
	group, err := getJSONStringValue(values[1], "group")
	if err != nil {
		return nil, err
	}

	if _, seekErr := storage.Seek(0, io.SeekStart); seekErr != nil {
		return nil, seekErr
	}
	c.Request.Body = io.NopCloser(storage)

	req := &ModelRequest{Model: model, Group: group}
	if path := strings.TrimSuffix(c.Request.URL.Path, "/"); path == "/v1/responses" || path == "/v1/responses/compact" || c.GetBool("responses_websocket") {
		refs, issue := responsefiles.References(requestBody)
		if issue != nil {
			return nil, issue
		}
		req.files = refs
	}
	return req, nil
}

func getJSONStringValue(result gjson.Result, field string) (string, error) {
	if !result.Exists() || result.Type == gjson.Null {
		return "", nil
	}
	if result.Type != gjson.String {
		return "", fmt.Errorf("field %s must be a string", field)
	}
	return result.String(), nil
}

func getModelRequest(c *gin.Context) (*ModelRequest, bool, error) {
	if model.IsResponseFilesPath(c.Request.URL.Path) && (c.Request.Method == http.MethodPost || c.Request.Method == http.MethodDelete) {
		return &ModelRequest{Model: responsefiles.Model}, true, nil
	}
	if c.GetString("expected_task_plugin_key") != "" {
		return &ModelRequest{Model: c.GetString("resolved_task_model")}, true, nil
	}
	var modelRequest ModelRequest
	shouldSelectChannel := true
	var err error
	if strings.Contains(c.Request.URL.Path, "/mj/") {
		relayMode := relayconstant.Path2RelayModeMidjourney(c.Request.URL.Path)
		if relayMode == relayconstant.RelayModeMidjourneyTaskFetch ||
			relayMode == relayconstant.RelayModeMidjourneyTaskFetchByCondition ||
			relayMode == relayconstant.RelayModeMidjourneyNotify ||
			relayMode == relayconstant.RelayModeMidjourneyTaskImageSeed {
			shouldSelectChannel = false
		} else {
			midjourneyRequest := taskdto.MidjourneyRequest{}
			err = common.UnmarshalBodyReusable(c, &midjourneyRequest)
			if err != nil {
				return nil, false, errors.New(i18n.T(c, i18n.MsgDistributorInvalidMidjourney, map[string]any{"Error": err.Error()}))
			}
			midjourneyModel, mjErr, success := service.GetMjRequestModel(relayMode, &midjourneyRequest)
			if mjErr != nil {
				return nil, false, fmt.Errorf("%s", mjErr.Description)
			}
			if midjourneyModel == "" {
				if !success {
					return nil, false, fmt.Errorf("%s", i18n.T(c, i18n.MsgDistributorInvalidParseModel))
				} else {
					// task fetch, task fetch by condition, notify
					shouldSelectChannel = false
				}
			}
			modelRequest.Model = midjourneyModel
		}
		c.Set("relay_mode", relayMode)
	} else if strings.Contains(c.Request.URL.Path, "/suno/") {
		relayMode := relayconstant.Path2RelaySuno(c.Request.Method, c.Request.URL.Path)
		if relayMode == relayconstant.RelayModeSunoFetch ||
			relayMode == relayconstant.RelayModeSunoFetchByID {
			shouldSelectChannel = false
		} else {
			modelName := service.CoverTaskActionToModelName(constant.TaskPlatformSuno, c.Param("action"))
			modelRequest.Model = modelName
		}
		c.Set("platform", string(constant.TaskPlatformSuno))
		c.Set("relay_mode", relayMode)
	} else if strings.Contains(c.Request.URL.Path, "/v1/videos/") && strings.HasSuffix(c.Request.URL.Path, "/remix") {
		relayMode := relayconstant.RelayModeVideoSubmit
		c.Set("relay_mode", relayMode)
		shouldSelectChannel = false
	} else if strings.Contains(c.Request.URL.Path, "/v1/videos") {
		//curl https://api.openai.com/v1/videos \
		//  -H "Authorization: Bearer $OPENAI_API_KEY" \
		//  -F "model=sora-2" \
		//  -F "prompt=A calico cat playing a piano on stage"
		//	-F input_reference="@image.jpg"
		relayMode := relayconstant.RelayModeUnknown
		if c.Request.Method == http.MethodPost {
			relayMode = relayconstant.RelayModeVideoSubmit
			req, err := getModelFromRequest(c)
			if err != nil {
				return nil, false, err
			}
			if req != nil {
				modelRequest.Model = req.Model
			}
		} else if c.Request.Method == http.MethodGet {
			relayMode = relayconstant.RelayModeVideoFetchByID
			shouldSelectChannel = false
			modelRequest.Model = getTaskOriginModelName(c)
		}
		c.Set("relay_mode", relayMode)
	} else if strings.Contains(c.Request.URL.Path, "/v1/video/generations") {
		relayMode := relayconstant.RelayModeUnknown
		if c.Request.Method == http.MethodPost {
			req, err := getModelFromRequest(c)
			if err != nil {
				return nil, false, err
			}
			modelRequest.Model = req.Model
			relayMode = relayconstant.RelayModeVideoSubmit
		} else if c.Request.Method == http.MethodGet {
			relayMode = relayconstant.RelayModeVideoFetchByID
			shouldSelectChannel = false
			modelRequest.Model = getTaskOriginModelName(c)
		}
		if _, ok := c.Get("relay_mode"); !ok {
			c.Set("relay_mode", relayMode)
		}
	} else if strings.HasPrefix(c.Request.URL.Path, "/v1beta/models/") || strings.HasPrefix(c.Request.URL.Path, "/v1/models/") {
		// Gemini API 路径处理: /v1beta/models/gemini-2.0-flash:generateContent
		relayMode := relayconstant.RelayModeGemini
		modelName := extractModelNameFromGeminiPath(c.Request.URL.Path)
		if modelName != "" {
			modelRequest.Model = modelName
		}
		c.Set("relay_mode", relayMode)
	} else if !strings.HasPrefix(c.Request.URL.Path, "/v1/audio/transcriptions") && !strings.Contains(c.Request.Header.Get("Content-Type"), "multipart/form-data") {
		req, err := getModelFromRequest(c)
		if err != nil {
			return nil, false, err
		}
		modelRequest.files = req.files
		modelRequest.Model = req.Model
	}
	if strings.HasPrefix(c.Request.URL.Path, "/v1/realtime") {
		//wss://api.openai.com/v1/realtime?model=gpt-4o-realtime-preview-2024-10-01
		modelRequest.Model = c.Query("model")
	}
	if strings.HasPrefix(c.Request.URL.Path, "/v1/moderations") {
		if modelRequest.Model == "" {
			modelRequest.Model = "text-moderation-stable"
		}
	}
	if strings.HasSuffix(c.Request.URL.Path, "embeddings") {
		if modelRequest.Model == "" {
			modelRequest.Model = c.Param("model")
		}
	}
	if strings.HasPrefix(c.Request.URL.Path, "/v1/images/generations") {
		modelRequest.Model = common.GetStringIfEmpty(modelRequest.Model, "dall-e")
	} else if strings.HasPrefix(c.Request.URL.Path, "/v1/images/edits") {
		//modelRequest.Model = common.GetStringIfEmpty(c.PostForm("model"), "gpt-image-1")
		contentType := c.ContentType()
		if slices.Contains([]string{gin.MIMEPOSTForm, gin.MIMEMultipartPOSTForm}, contentType) {
			req, err := getModelFromRequest(c)
			if err == nil && req.Model != "" {
				modelRequest.Model = req.Model
			}
		}
	}
	if strings.HasPrefix(c.Request.URL.Path, "/v1/audio") {
		relayMode := relayconstant.RelayModeAudioSpeech
		if strings.HasPrefix(c.Request.URL.Path, "/v1/audio/speech") {

			modelRequest.Model = common.GetStringIfEmpty(modelRequest.Model, "tts-1")
		} else if strings.HasPrefix(c.Request.URL.Path, "/v1/audio/translations") {
			// 先尝试从请求读取
			if req, err := getModelFromRequest(c); err == nil && req.Model != "" {
				modelRequest.Model = req.Model
			}
			modelRequest.Model = common.GetStringIfEmpty(modelRequest.Model, "whisper-1")
			relayMode = relayconstant.RelayModeAudioTranslation
		} else if strings.HasPrefix(c.Request.URL.Path, "/v1/audio/transcriptions") {
			// 先尝试从请求读取
			if req, err := getModelFromRequest(c); err == nil && req.Model != "" {
				modelRequest.Model = req.Model
			}
			modelRequest.Model = common.GetStringIfEmpty(modelRequest.Model, "whisper-1")
			relayMode = relayconstant.RelayModeAudioTranscription
		}
		c.Set("relay_mode", relayMode)
	}
	if strings.HasPrefix(c.Request.URL.Path, "/pg/chat/completions") {
		// playground chat completions
		req, err := getModelFromRequest(c)
		if err != nil {
			return nil, false, err
		}
		modelRequest.Model = req.Model
		modelRequest.Group = req.Group
		common.SetContextKey(c, constant.ContextKeyTokenGroup, modelRequest.Group)
	}

	if strings.HasPrefix(c.Request.URL.Path, "/v1/responses/compact") && modelRequest.Model != "" {
		modelRequest.Model = ratio_setting.WithCompactModelSuffix(modelRequest.Model)
	}
	return &modelRequest, shouldSelectChannel, nil
}

// 修复 #4834: GET /v1/video/generations/:task_id && /v1/video/:task_id 此前不解析 model，
// 当 token 启用「可用模型限制」时，下游 modelLimitEnable 校验会因
// modelRequest.Model 为空而误报 "This token has no access to model"。
// 从已存储的任务记录中回填 OriginModelName 即可让校验走在正确的模型上。
func getTaskOriginModelName(c *gin.Context) string {
	if !common.GetContextKeyBool(c, constant.ContextKeyTokenModelLimitEnabled) {
		return ""
	}

	taskId := c.Param("task_id")
	if taskId == "" {
		// jimeng adapter
		taskId = c.GetString("task_id")
	}
	if taskId == "" {
		return ""
	}

	userId := c.GetInt("id")
	if task, exist, err := model.GetByTaskId(userId, taskId); err == nil && exist && task != nil {
		return task.Properties.OriginModelName
	}
	return ""
}

func SetupContextForSelectedChannel(c *gin.Context, channel *model.Channel, modelName string) *types.NewAPIError {
	c.Set("original_model", modelName) // for retry
	if channel == nil {
		return types.NewError(errors.New("channel is nil"), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}
	common.SetContextKey(c, constant.ContextKeyChannelId, channel.Id)
	common.SetContextKey(c, constant.ContextKeyChannelName, channel.Name)
	common.SetContextKey(c, constant.ContextKeyChannelType, channel.Type)
	common.SetContextKey(c, constant.ContextKeyChannelCreateTime, channel.CreatedTime)
	common.SetContextKey(c, constant.ContextKeyChannelSetting, channel.GetSetting())
	// Apply the selected channel's policy before claiming a session or key.
	// Retries select through this same entry point.
	if err := mediainput.Check(c); err != nil {
		return err
	}
	otherSettings := channel.GetOtherSettings()
	expected := c.GetString("expected_task_plugin_key")
	common.SetContextKey(c, constant.ContextKeyProviderPlugin, nil)
	if expected == "" && (channel.Type == constant.ChannelTypeTaskPlugin || channel.Type == constant.ChannelTypeNewAPI) && c.Request != nil {
		generation := jsplugin.DefaultRegistry.Generation()
		bindings := generation.LookupEndpointCandidates(c.Request.Method, c.Request.URL.Path, modelName)
		for _, binding := range bindings {
			if !channel.GetSetting().BindsTaskPlugin(binding.Plugin.Meta.Key) {
				continue
			}
			if _, provider := binding.Plugin.Meta.ChannelRelayRoute(otherSettings.PluginRoutes, c.Request.URL.Path, modelName); provider {
				continue
			}
			expected = binding.Plugin.Meta.Key
			c.Set("expected_task_plugin_key", expected)
			c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{Generation: generation, Plugin: binding.Plugin})
			c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{Generation: generation, Plugin: binding.Plugin, Protocol: binding.Protocol, Operation: binding.Operation, Model: modelName, Candidates: []jsplugin.ProtocolBinding{binding}})
			break
		}
	}
	if expected != "" {
		if (channel.Type != constant.ChannelTypeTaskPlugin && channel.Type != constant.ChannelTypeNewAPI) || !channel.GetSetting().BindsTaskPlugin(expected) {
			return types.NewErrorWithStatusCode(errors.New("channel is not bound to the requested plugin"), types.ErrorCodeGetChannelFailed, http.StatusServiceUnavailable)
		}
		c.Set("platform", expected)
		c.Set("task_plugin_key", expected)
	} else if channel.Type == constant.ChannelTypeTaskPlugin {
		generation := jsplugin.DefaultRegistry.Generation()
		plugin, ok := generation.Get(channel.GetSetting().TaskPluginKey)
		if !ok || !plugin.Meta.HasProviderPart() {
			return types.NewErrorWithStatusCode(errors.New("provider plugin unavailable"), types.ErrorCodeGetChannelFailed, http.StatusServiceUnavailable)
		}
		common.SetContextKey(c, constant.ContextKeyProviderPlugin, jsplugin.PinnedPlugin{Generation: generation, Plugin: plugin})
		otherSettings.AdvancedCustom = plugin.Meta.ChannelRelayConfig(plugin.ChannelConfigFor(otherSettings.PluginConfig), otherSettings.PluginRoutes)
	}
	common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, otherSettings)
	paramOverride := channel.GetParamOverride()
	headerOverride := channel.GetHeaderOverride()
	if mergedParam, applied := service.ApplyChannelAffinityOverrideTemplate(c, paramOverride); applied {
		paramOverride = mergedParam
	}
	common.SetContextKey(c, constant.ContextKeyChannelParamOverride, paramOverride)
	common.SetContextKey(c, constant.ContextKeyChannelHeaderOverride, headerOverride)
	var organization string
	if channel.OpenAIOrganization != nil {
		organization = *channel.OpenAIOrganization
	}
	common.SetContextKey(c, constant.ContextKeyChannelOrganization, organization)
	common.SetContextKey(c, constant.ContextKeyChannelAutoBan, channel.GetAutoBan())
	common.SetContextKey(c, constant.ContextKeyChannelModelMapping, channel.GetModelMapping())
	common.SetContextKey(c, constant.ContextKeyChannelStatusCodeMapping, channel.GetStatusCodeMapping())

	key, index, pinned, pinnedErr := pinnedCodexRootChannelKey(c, channel)
	if pinnedErr != nil {
		return types.NewError(pinnedErr, types.ErrorCodeChannelNoAvailableKey, types.ErrOptionWithSkipRetry())
	}
	if value, exists := c.Get("responses_websocket_pin"); exists {
		pin, _ := value.(ResponsesWSConnectionPin)
		if pin.ChannelID != 0 {
			current, keyErr := channel.GetEnabledKeyAt(pin.KeyIndex)
			if channel.Id != pin.ChannelID || keyErr != nil || current != pin.Key || pinned && (key != pin.Key || index != pin.KeyIndex) {
				return types.NewErrorWithStatusCode(errors.New("upstream credential changed; reconnect required"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
			}
			key, index, pinned = current, pin.KeyIndex, true
		}
	}

	key, index, pinned, fileErr := checkFileChannel(c, channel, key, index, pinned)
	if fileErr != nil {
		return fileErr
	}
	var newAPIError *types.NewAPIError
	if !pinned {
		if rawFallback, found := c.Get(codexFallbackChannelKeyContextKey); found {
			if fallback, ok := rawFallback.(codexFallbackChannelKey); ok && fallback.channelID == channel.Id && fallback.key != "" {
				currentKey, keyErr := channel.GetEnabledKeyAt(fallback.index)
				if keyErr == nil && currentKey == fallback.key && codexRootChannelKeyFingerprint(currentKey) == fallback.fingerprint {
					key, index = currentKey, fallback.index
				} else {
					return types.NewErrorWithStatusCode(errors.New("channel credential changed; retry the request"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
				}
			} else {
				key, index, newAPIError = channel.GetNextEnabledKey()
			}
		} else {
			key, index, newAPIError = channel.GetNextEnabledKey()
		}
	}
	if newAPIError != nil {
		return newAPIError
	}
	if common.GetContextKeyBool(c, constant.ContextKeyCodexBackgroundDelegated) && !relaychannel.IsCodex2APIPolicyDestination(channel.GetBaseURL(), key) {
		return types.NewErrorWithStatusCode(errors.New("background channel authorization changed; retry the request"), types.ErrorCodeAccessDenied, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	common.SetContextKey(c, constant.ContextKeyChannelIsMultiKey, channel.ChannelInfo.IsMultiKey)
	common.SetContextKey(c, constant.ContextKeyChannelMultiKeyIndex, index)
	// c.Request.Header.Set("Authorization", fmt.Sprintf("Bearer %s", key))
	if model.IsResponseFilesPath(c.Request.URL.Path) {
		common.SetContextKey(c, constant.ContextKeyResponseFileProject, fileProjectHash(channel, key))
	}
	common.SetContextKey(c, constant.ContextKeyChannelKey, key)
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, channel.GetBaseURL())

	common.SetContextKey(c, constant.ContextKeySystemPromptOverride, false)

	// TODO: api_version统一
	switch channel.Type {
	case constant.ChannelTypeAzure:
		c.Set("api_version", channel.Other)
	case constant.ChannelTypeVertexAi:
		c.Set("region", channel.Other)
	case constant.ChannelTypeXunfei:
		c.Set("api_version", channel.Other)
	case constant.ChannelTypeGemini:
		c.Set("api_version", channel.Other)
	case constant.ChannelTypeAli:
		c.Set("plugin", channel.Other)
	case constant.ChannelCloudflare:
		c.Set("api_version", channel.Other)
	case constant.ChannelTypeMokaAI:
		c.Set("api_version", channel.Other)
	case constant.ChannelTypeCoze:
		c.Set("bot_id", channel.Other)
	}
	return nil
}

// extractModelNameFromGeminiPath 从 Gemini API URL 路径中提取模型名
// 输入格式: /v1beta/models/gemini-2.0-flash:generateContent
// 输出: gemini-2.0-flash
func extractModelNameFromGeminiPath(path string) string {
	// 查找 "/models/" 的位置
	modelsPrefix := "/models/"
	modelsIndex := strings.Index(path, modelsPrefix)
	if modelsIndex == -1 {
		return ""
	}

	// 从 "/models/" 之后开始提取
	startIndex := modelsIndex + len(modelsPrefix)
	if startIndex >= len(path) {
		return ""
	}

	// 查找 ":" 的位置，模型名在 ":" 之前
	colonIndex := strings.Index(path[startIndex:], ":")
	if colonIndex == -1 {
		// 如果没有找到 ":"，返回从 "/models/" 到路径结尾的部分
		return path[startIndex:]
	}

	// 返回模型名部分
	return path[startIndex : startIndex+colonIndex]
}
