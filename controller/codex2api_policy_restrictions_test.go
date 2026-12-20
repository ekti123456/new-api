package controller

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPolicyRestrictionAdminEndpointsRequireRootAndReleasePersistently(t *testing.T) {
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.CodexPolicyDeviceBlock{}, &model.CodexPolicyDecision{}, &model.CodexPolicyRestrictionEvent{}))
	common.OptionMapRWMutex.Lock()
	previous := common.OptionMap
	common.OptionMap = map[string]string{common.CodexPolicyOption: `{"enabled":true,"identity_forward_enabled":true,"ip_block_enabled":true,"strike_enabled":true,"ban_after":2,"window_seconds":604800,"bindings":[]}`}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() { common.OptionMapRWMutex.Lock(); common.OptionMap = previous; common.OptionMapRWMutex.Unlock() })
	rootKey, userKey := "restriction-root", "restriction-user"
	root := model.User{Username: "policy-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, AuthVersion: 1, AccessToken: &rootKey, AffCode: "policy-root"}
	user := model.User{Username: "policy-user", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AuthVersion: 1, AccessToken: &userKey, AffCode: "policy-user"}
	require.NoError(t, db.Create(&root).Error)
	require.NoError(t, db.Create(&user).Error)
	now := time.Now().Unix()
	block := model.CodexPolicyDeviceBlock{InstallationID: "93fbeba1-f721-4ad7-aeca-d09ade763ffe", UserID: user.Id, DecisionID: "endpoint-release", CreatedAt: now, ExpiresAt: now + 3600}
	require.NoError(t, db.Create(&block).Error)
	router := gin.New()
	require.NoError(t, router.SetTrustedProxies(nil))
	routes := router.Group("/policy", middleware.RootAuth())
	routes.GET("/devices", ListCodex2APIPolicyDeviceBlocks)
	routes.GET("/details", GetCodex2APIPolicyRestrictions)
	routes.POST("/release", ReleaseCodex2APIPolicyRestrictions)
	for _, key := range []string{"", userKey, rootKey} {
		request := httptest.NewRequest(http.MethodGet, "/policy/devices", nil)
		request.Header.Set("Authorization", "Bearer "+key)
		request.RemoteAddr = "203.0.113.42:1234"
		request.Header.Set("X-Codex-Installation-Id", block.InstallationID)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if key != rootKey {
			assert.Contains(t, []int{401, 403}, recorder.Code)
			continue
		}
		require.Equal(t, 200, recorder.Code, recorder.Body.String())
		assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
		var page struct {
			Data struct {
				Items []model.CodexPolicyDeviceBlockView `json:"items"`
				Total int64                              `json:"total"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &page))
		require.Len(t, page.Data.Items, 1)
		assert.Equal(t, int64(1), page.Data.Total)
	}
	request := httptest.NewRequest(http.MethodGet, "/policy/details?installation_id=93fbeba1-f721-4ad7-aeca-d09ade763ffe", nil)
	request.Header.Set("Authorization", "Bearer "+rootKey)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, 200, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), block.InstallationID)
	assert.Contains(t, recorder.Body.String(), `"policy_disabled":false`)
	raw, err := common.Marshal(model.CodexPolicyRelease{UserID: user.Id, Devices: []model.CodexPolicyDeviceRelease{{InstallationID: block.InstallationID, DecisionID: block.DecisionID}}, Reason: "reviewed"})
	require.NoError(t, err)
	for index, expected := range []int{200, 409} {
		request = httptest.NewRequest(http.MethodPost, "/policy/release", strings.NewReader(string(raw)))
		request.Header.Set("Authorization", "Bearer "+rootKey)
		recorder = httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		require.Equal(t, expected, recorder.Code, "attempt %d: %s", index, recorder.Body.String())
	}
	// Reload the row rather than relying on an in-process allow-list/cache.
	var stored model.CodexPolicyDeviceBlock
	require.NoError(t, db.Where("installation_id = ?", block.InstallationID).First(&stored).Error)
	assert.Positive(t, stored.RevokedAt)
	assert.Equal(t, root.Id, stored.RevokedBy)
	assert.Equal(t, "reviewed", stored.RevokeReason)
	blocked, err := model.IsCodexPolicyDeviceBlocked(block.InstallationID, time.Now())
	require.NoError(t, err)
	assert.False(t, blocked)

	// A release changes only the current ban; it must not grant a lasting
	// exemption in the authenticated access middleware or the next policy write.
	router.GET("/access", middleware.UserAuth(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	for _, decisionID := range []string{"", "new-violation-after-release"} {
		expected := http.StatusNoContent
		if decisionID != "" {
			result, err := model.ApplyCodexPolicyDecision(model.CodexPolicyDecisionInput{
				Decision: model.CodexPolicyDecision{
					DecisionID: decisionID, RequestID: "new-request", UserID: user.Id, InstallationID: block.InstallationID, ClientIP: "203.0.113.42",
					Action: "block", ReasonCode: model.CodexPolicyReasonUpstreamCyberPolicy, StrikeEligible: true,
				},
				AuditEnabled: true, StrikeEnabled: true, DeviceBlockEnabled: true, BanAfter: 1, WindowSeconds: 3600,
			})
			require.NoError(t, err)
			require.True(t, result.DeviceBlocked)
			expected = http.StatusForbidden
		}
		request = httptest.NewRequest(http.MethodGet, "/access", nil)
		request.Header.Set("Authorization", "Bearer "+userKey)
		request.RemoteAddr = "203.0.113.42:1234"
		request.Header.Set("X-Codex-Installation-Id", block.InstallationID)
		recorder = httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		require.Equal(t, expected, recorder.Code, recorder.Body.String())
	}
	// Re-submitting the previous confirmation must not revoke this new ban.
	request = httptest.NewRequest(http.MethodPost, "/policy/release", strings.NewReader(string(raw)))
	request.Header.Set("Authorization", "Bearer "+rootKey)
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	blocked, err = model.IsCodexPolicyDeviceBlocked(block.InstallationID, time.Now())
	require.NoError(t, err)
	assert.True(t, blocked)
	// All three POST attempts enqueue an audit row. Do not restore the
	// process-wide database handles while a background write is outstanding.
	require.Eventually(t, func() bool {
		var count int64
		return db.Model(&model.Log{}).Where("user_id = ? AND type = ?", root.Id, model.LogTypeManage).Count(&count).Error == nil && count == 3
	}, 2*time.Second, 5*time.Millisecond)
}

func TestCYBReviewRootCanToggleBeforeFirstIncident(t *testing.T) {
	db := setupManageUserTestDB(t)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	user := model.User{Username: "cyb-target", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AffCode: "review-target"}
	root := model.User{Username: "cyb-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, AffCode: "review-root", AccessToken: common.GetPointer("cyb-root-key")}
	require.NoError(t, db.Create(&user).Error)
	require.NoError(t, db.Create(&root).Error)
	router := gin.New()
	router.PUT("/users/:id", middleware.RootAuth(), UpdateCYBReview)
	var writes int64
	update := func(payload gin.H) int {
		body, err := common.Marshal(payload)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPut, "/users/"+strconv.Itoa(user.Id), bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer cyb-root-key")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		// Rejected writes use the asynchronous admin audit fallback. Wait for
		// its record before changing roles or closing the shared test database.
		writes++
		require.Eventually(t, func() bool {
			var logged int64
			return db.Model(&model.Log{}).Where("user_id = ? AND type = ?", root.Id, model.LogTypeManage).Count(&logged).Error == nil && logged == writes
		}, 2*time.Second, 5*time.Millisecond)
		return w.Code
	}
	change := func(field string, enabled bool) int {
		return update(gin.H{"field": field, "enabled": enabled})
	}
	require.Equal(t, 200, change("cyb_request_filter", true))
	for _, want := range [][2]bool{{false, true}, {false, false}, {true, false}, {true, true}} {
		require.Equal(t, 200, change("cyb_request_filter", want[0]))
		require.Equal(t, 200, change("cyb_codex_review", want[1]))
		require.NoError(t, db.First(&user, user.Id).Error)
		assert.Zero(t, user.FirstCYBAt, "a manual change must not manufacture a CYB decision")
		rows := cybReviewUserRows([]*model.User{&user})
		assert.Equal(t, want[0], rows[0].RequestFilter)
		assert.Equal(t, want[1], rows[0].CodexReview)
		data, err := common.Marshal(user)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "first_cyb_at")
		assert.NotContains(t, string(data), "cyb_request_filter")
	}
	require.Equal(t, 400, update(gin.H{"field": "cyb_request_filter"}))
	require.Equal(t, 400, update(gin.H{"field": "cyb_request_filter", "reset": true, "enabled": true}))
	require.Equal(t, 200, update(gin.H{"field": "cyb_request_filter", "reset": true}))
	require.NoError(t, db.First(&user, user.Id).Error)
	assert.False(t, user.CYBRequestFilterManual)
	assert.True(t, user.CYBCodexReviewManual)
	require.Equal(t, 400, change("role", true))
	require.NoError(t, db.Model(&user).Update("role", common.RoleAdminUser).Error)
	assert.Equal(t, 409, change("cyb_request_filter", true))
	require.NoError(t, db.Model(&user).Update("role", common.RoleCommonUser).Error)
	require.NoError(t, db.Delete(&user).Error)
	assert.Equal(t, 409, change("cyb_request_filter", false))
}

func TestCYBReviewRegistrationWindowOnAdminList(t *testing.T) {
	now := time.Now().Unix()
	users := []*model.User{
		{CreatedAt: now - 6*86400, Role: common.RoleCommonUser},
		{CreatedAt: now - 8*86400, Role: common.RoleCommonUser},
		{CreatedAt: now, Role: common.RoleAdminUser},
	}
	common.OptionMapRWMutex.Lock()
	oldMap := common.OptionMap
	common.OptionMap = map[string]string{}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = oldMap
		common.OptionMapRWMutex.Unlock()
	})
	for _, tc := range []struct {
		option string
		want   []bool
	}{
		{"", []bool{true, false, false}},
		{`{"window_seconds":60}`, []bool{true, false, false}},
		{`{"new_user_review_days":14}`, []bool{true, true, false}},
		{`{"new_user_review_days":0}`, []bool{false, false, false}},
	} {
		if tc.option != "" {
			common.OptionMapRWMutex.Lock()
			common.OptionMap[common.CodexPolicyOption] = tc.option
			common.OptionMapRWMutex.Unlock()
		}
		rows := cybReviewUserRows(users)
		for i, want := range tc.want {
			assert.Equal(t, want, rows[i].RequestFilter, "settings=%s user=%d", tc.option, i)
			assert.Equal(t, want, rows[i].CodexReview, "settings=%s user=%d", tc.option, i)
			assert.Zero(t, rows[i].CYBReview.FirstCYBAt)
		}
		wire, err := common.Marshal(rows[0])
		require.NoError(t, err)
		assert.Contains(t, string(wire), `"first_cyb_at":0`)
		assert.Contains(t, string(wire), `"cyb_request_filter":`+strconv.FormatBool(tc.want[0]))
		assert.Contains(t, string(wire), `"cyb_codex_review":`+strconv.FormatBool(tc.want[0]))
	}
}
