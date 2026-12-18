package model

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCYBReviewRegistrationBoundaries(t *testing.T) {
	const start int64 = 1741381200
	const day = 86400
	u := User{CreatedAt: start, Role: common.RoleCommonUser}
	for _, tc := range []struct {
		name      string
		days      int32
		age       int64
		remaining int64
	}{
		{"registration", 7, 0, 7}, {"one second before expiry", 7, 7*day - 1, 1},
		{"exact expiry", 7, 7 * day, 0}, {"recent user and shorter window", 3, 4 * day, 0},
		{"longer window", 14, 8 * day, 6}, {"disabled", 0, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := u.CYBReviewAt(start+tc.age, tc.days)
			assert.Equal(t, tc.remaining, r.NewUserDaysLeft)
			assert.Equal(t, tc.remaining > 0, r.RequestFilter)
			assert.Equal(t, tc.remaining > 0, r.CodexReview)
			assert.Zero(t, r.FirstCYBAt)
		})
	}
	u.CreatedAt = 0
	assert.Equal(t, CYBReview{}, u.CYBReviewAt(start, 7), "an unknown registration date is not a newly registered user")
}

func TestCYBReviewOverridesSurviveEnrollmentAndDurationChanges(t *testing.T) {
	truncateTables(t)
	now := time.Now().Unix()
	for _, history := range []bool{false, true} {
		name := "first"
		if history {
			name = "backfill"
		}
		t.Run(name, func(t *testing.T) {
			user := createCodexPolicyTestUser(t, common.RoleCommonUser)
			require.NoError(t, SetCYBReview(user.Id, "cyb_request_filter", common.GetPointer(false)))
			require.NoError(t, SetCYBReview(user.Id, "cyb_codex_review", common.GetPointer(true)))
			require.NoError(t, DB.First(&user, user.Id).Error)
			for _, days := range []int32{0, 7, 30} {
				state := user.CYBReviewAt(now, days)
				assert.False(t, state.RequestFilter)
				assert.True(t, state.CodexReview)
				assert.Zero(t, state.FirstCYBAt)
			}
			require.NoError(t, SetCYBReview(user.Id, "cyb_codex_review", nil))
			require.NoError(t, DB.First(&user, user.Id).Error)
			assert.False(t, user.CYBReviewAt(now, 0).CodexReview)
			assert.True(t, user.CYBReviewAt(now, 7).CodexReview)
			var count int64
			require.NoError(t, DB.Model(&CodexPolicyDecision{}).Where("user_id = ?", user.Id).Count(&count).Error)
			assert.Zero(t, count)
			input := codexPolicyTestInput(user.Id, "review-"+name, now)
			input.StrikeEnabled = false
			if history {
				require.NoError(t, DB.Create(&input.Decision).Error)
				require.NoError(t, backfillCYBReview())
			} else {
				_, err := ApplyCodexPolicyDecision(input)
				require.NoError(t, err)
			}
			require.NoError(t, DB.First(&user, user.Id).Error)
			state := user.CYBReviewAt(now+15*86400, 0)
			assert.Equal(t, now, state.FirstCYBAt)
			assert.False(t, state.RequestFilter, "manual off survives first incident")
			assert.True(t, state.CodexReview, "automatic review stays on after the window")
			assert.Zero(t, state.NewUserDaysLeft)
			require.NoError(t, SetCYBReview(user.Id, "cyb_request_filter", nil))
			require.NoError(t, DB.First(&user, user.Id).Error)
			state = user.CYBReviewAt(now+15*86400, 0)
			assert.True(t, state.RequestFilter)
			assert.False(t, state.RequestFilterManual)
		})
	}
}

func TestCYBReviewCachedIdentityAndFreshAuthenticationAgreeWithList(t *testing.T) {
	truncateTables(t)
	user := createCodexPolicyTestUser(t, common.RoleCommonUser)
	now := time.Now().Unix()
	require.NoError(t, DB.Model(&user).Update("created_at", now-3*86400).Error)
	require.NoError(t, SetCYBReview(user.Id, "cyb_codex_review", common.GetPointer(false)))
	require.NoError(t, DB.First(&user, user.Id).Error)
	common.OptionMapRWMutex.Lock()
	previous := common.OptionMap
	common.OptionMap = map[string]string{}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() { common.OptionMapRWMutex.Lock(); common.OptionMap = previous; common.OptionMapRWMutex.Unlock() })
	cached := &UserBase{Id: user.Id}
	fresh := user.ToBaseUser()
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{`{"new_user_review_days":7}`, true}, {`{"new_user_review_days":2}`, false}, {`{"new_user_review_days":0}`, false}, {`{"new_user_review_days":4}`, true},
	} {
		common.OptionMapRWMutex.Lock()
		common.OptionMap[common.CodexPolicyOption] = tc.raw
		common.OptionMapRWMutex.Unlock()
		list := user.CYBReviewAt(now, common.NewUserReviewDays())
		assert.Equal(t, tc.want, list.RequestFilter)
		assert.False(t, list.CodexReview)
		for _, identity := range []*UserBase{fresh, cached} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			require.NoError(t, identity.LoadCYBReview(c))
			assert.Equal(t, list.RequestFilter, common.GetContextKeyBool(c, constant.ContextKeyCYBRequestFilter))
			assert.Equal(t, list.CodexReview, common.GetContextKeyBool(c, constant.ContextKeyCYBCodexReview))
		}
	}
	require.NoError(t, SetCYBReview(user.Id, "cyb_codex_review", nil))
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	require.NoError(t, cached.LoadCYBReview(c))
	assert.True(t, common.GetContextKeyBool(c, constant.ContextKeyCYBCodexReview))
}
