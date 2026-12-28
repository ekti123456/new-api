package constant

type ContextKey string

const (
	ContextKeyResponseFile        ContextKey = "response_file_binding"
	ContextKeyResponseFileProject ContextKey = "response_file_project_hash"
	ContextKeyTokenCountMeta      ContextKey = "token_count_meta"
	ContextKeyPromptTokens        ContextKey = "prompt_tokens"
	ContextKeyEstimatedTokens     ContextKey = "estimated_tokens"

	ContextKeyOriginalModel    ContextKey = "original_model"
	ContextKeyRequestStartTime ContextKey = "request_start_time"

	/* token related keys */
	ContextKeyTokenUnlimited         ContextKey = "token_unlimited_quota"
	ContextKeyTokenKey               ContextKey = "token_key"
	ContextKeyTokenId                ContextKey = "token_id"
	ContextKeyTokenGroup             ContextKey = "token_group"
	ContextKeyTokenSpecificChannelId ContextKey = "specific_channel_id"
	ContextKeyTokenModelLimitEnabled ContextKey = "token_model_limit_enabled"
	ContextKeyTokenModelLimit        ContextKey = "token_model_limit"
	ContextKeyTokenCrossGroupRetry   ContextKey = "token_cross_group_retry"
	ContextKeyTokenAutoGroups        ContextKey = "token_auto_groups"

	/* channel related keys */
	ContextKeyChannelId                ContextKey = "channel_id"
	ContextKeyChannelName              ContextKey = "channel_name"
	ContextKeyChannelCreateTime        ContextKey = "channel_create_time"
	ContextKeyChannelBaseUrl           ContextKey = "base_url"
	ContextKeyChannelType              ContextKey = "channel_type"
	ContextKeyChannelSetting           ContextKey = "channel_setting"
	ContextKeyChannelOtherSetting      ContextKey = "channel_other_setting"
	ContextKeyChannelParamOverride     ContextKey = "param_override"
	ContextKeyChannelHeaderOverride    ContextKey = "header_override"
	ContextKeyChannelOrganization      ContextKey = "channel_organization"
	ContextKeyChannelAutoBan           ContextKey = "auto_ban"
	ContextKeyChannelModelMapping      ContextKey = "model_mapping"
	ContextKeyChannelStatusCodeMapping ContextKey = "status_code_mapping"
	ContextKeyChannelIsMultiKey        ContextKey = "channel_is_multi_key"
	ContextKeyChannelMultiKeyIndex     ContextKey = "channel_multi_key_index"
	ContextKeyChannelKey               ContextKey = "channel_key"
	// ContextKeyCodexRootChannelPinned marks a root or verified derived Codex
	// request that must stay on the conversation's original channel and key.
	// The relay retry path treats this as strict routing and never falls back.
	ContextKeyCodexRootChannelPinned ContextKey = "codex_root_channel_pinned"
	// A background model was delegated to a configured Codex2API destination;
	// keep its response instead of retrying an unpublished model on another key.
	ContextKeyCodexBackgroundDelegated ContextKey = "codex_background_delegated"
	// ContextKeyChannelAffinityUserAgentRouted marks requests routed by a
	// User-Agent/channel-pool rule. These requests remain visible in consume
	// and error logs but are excluded from model performance metrics.
	ContextKeyChannelAffinityUserAgentRouted ContextKey = "channel_affinity_user_agent_routed"
	// ContextKeyUserAgentRoutingSystemWhitelist marks a request whose UA matched
	// the global UA routing allowlist. Legacy UA affinity rules must not
	// override that allowlist, while non-UA Codex/Claude affinity can continue.
	ContextKeyUserAgentRoutingSystemWhitelist ContextKey = "user_agent_routing_system_whitelist"

	ContextKeyAutoGroup           ContextKey = "auto_group"
	ContextKeyAutoGroupIndex      ContextKey = "auto_group_index"
	ContextKeyAutoGroupRetryIndex ContextKey = "auto_group_retry_index"

	/* user related keys */
	ContextKeyUserId           ContextKey = "id"
	ContextKeyUserSetting      ContextKey = "user_setting"
	ContextKeyUserQuota        ContextKey = "user_quota"
	ContextKeyUserStatus       ContextKey = "user_status"
	ContextKeyCYBRequestFilter ContextKey = "cyb_request_filter"
	ContextKeyCYBCodexReview   ContextKey = "cyb_codex_review"
	ContextKeyUserRole         ContextKey = "user_role"
	ContextKeyUserEmail        ContextKey = "user_email"
	ContextKeyUserGroup        ContextKey = "user_group"
	ContextKeyUsingGroup       ContextKey = "group"
	ContextKeyUserName         ContextKey = "username"
	// ContextKeyUserAgentRoutingWhitelist bypasses User-Agent channel routing
	// for the authenticated user and leaves the request on normal dispatch.
	ContextKeyUserAgentRoutingWhitelist ContextKey = "user_agent_routing_whitelist"
	// ContextKeyUserConcurrencyLimit stores the raw per-user override:
	// -1 inherits the system default, 0 is unlimited, and positive values are explicit limits.
	ContextKeyUserConcurrencyLimit ContextKey = "user_concurrency_limit"

	ContextKeyLocalCountTokens ContextKey = "local_count_tokens"

	ContextKeySystemPromptOverride ContextKey = "system_prompt_override"

	// ContextKeyFileSourcesToCleanup stores file sources that need cleanup when request ends
	ContextKeyFileSourcesToCleanup ContextKey = "file_sources_to_cleanup"

	// ContextKeyAdminRejectReason stores an admin-only reject/block reason extracted from upstream responses.
	// It is not returned to end users, but can be persisted into consume/error logs for debugging.
	ContextKeyAdminRejectReason ContextKey = "admin_reject_reason"

	// ContextKeyLanguage stores the user's language preference for i18n
	ContextKeyLanguage ContextKey = "language"
	ContextKeyIsStream ContextKey = "is_stream"

	// ContextKeyAuditLogged marks that the current request has already recorded
	// a manage/operation audit log inside the handler. When set, the admin-audit
	// fallback in authHelper (finishAdminAudit) skips its record to avoid
	// duplicate entries.
	ContextKeyAuditLogged ContextKey = "audit_logged"
)

const // ContextKeyConsumeLog holds the *model.RecordConsumeLogParams of the
// request's last consume log, which request plugin report hooks read.
ContextKeyConsumeLog ContextKey = "consume_log"

const // ContextKeyProviderPlugin holds the jsplugin.PinnedPlugin whose relay
// routes serve this request on a task plugin channel.
ContextKeyProviderPlugin ContextKey = "provider_plugin"

const // ContextKeyUpstreamRequestOrigin is the scheme and host of the last upstream
// request, which differs from the base URL for absolute Advanced Custom routes
// and for adaptors that build official endpoints themselves.
ContextKeyUpstreamRequestOrigin ContextKey = "upstream_request_origin"

const ContextKeyChannelConstraints ContextKey = "channel_constraints"

const ContextKeyOriginTasks ContextKey = "origin_tasks"
