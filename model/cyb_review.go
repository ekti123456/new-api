package model

import (
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// CYBReview is the effective state returned only by the administrative user list.
type CYBReview struct {
	FirstCYBAt          int64 `json:"first_cyb_at" gorm:"column:first_cyb_at"`
	RequestFilter       bool  `json:"cyb_request_filter" gorm:"column:cyb_request_filter"`
	CodexReview         bool  `json:"cyb_codex_review" gorm:"column:cyb_codex_review"`
	RequestFilterManual bool  `json:"cyb_request_filter_manual" gorm:"column:cyb_request_filter_manual"`
	CodexReviewManual   bool  `json:"cyb_codex_review_manual" gorm:"column:cyb_codex_review_manual"`
	NewUserDaysLeft     int64 `json:"new_user_review_days_left" gorm:"-"`
}

type cybReviewFlags struct {
	CYBReview `gorm:"embedded"`
	Role      int
	CreatedAt int64
}

func (user *User) reviewFlags() *cybReviewFlags {
	return &cybReviewFlags{
		Role:      user.Role,
		CreatedAt: user.CreatedAt,
		CYBReview: CYBReview{
			FirstCYBAt:          user.FirstCYBAt,
			RequestFilter:       user.CYBRequestFilter,
			CodexReview:         user.CYBCodexReview,
			RequestFilterManual: user.CYBRequestFilterManual,
			CodexReviewManual:   user.CYBCodexReviewManual,
		},
	}
}

// Derive the window from registration. Each day lasts 24 hours independent of time zone.
func (f cybReviewFlags) effective(now int64, days int32) CYBReview {
	if f.Role >= common.RoleAdminUser {
		return CYBReview{FirstCYBAt: f.FirstCYBAt}
	}
	state := f.CYBReview
	if f.FirstCYBAt > 0 {
		// Old releases initialized both fields to true on first CYB. A stored
		// false on those accounts already represents an operator decision.
		state.RequestFilterManual = state.RequestFilterManual || !state.RequestFilter
		state.CodexReviewManual = state.CodexReviewManual || !state.CodexReview
		return state
	}

	const day = 86400
	if f.CreatedAt > 0 && days > 0 {
		remaining := int64(days)*day - max(0, now-f.CreatedAt)
		if remaining > 0 {
			state.NewUserDaysLeft = (remaining + day - 1) / day
		}
	}
	if !state.RequestFilterManual {
		state.RequestFilter = state.NewUserDaysLeft > 0
	}
	if !state.CodexReviewManual {
		state.CodexReview = state.NewUserDaysLeft > 0
	}
	return state
}

func (user *User) CYBReviewAt(now int64, days int32) CYBReview {
	if user.DeletedAt.Valid {
		return CYBReview{FirstCYBAt: user.FirstCYBAt}
	}
	return user.reviewFlags().effective(now, days)
}

// Reuse a freshly read user, otherwise fetch only policy inputs. A Redis
// snapshot must not pin an administrator's old decision on another replica.
func (user *UserBase) LoadCYBReview(c *gin.Context) error {
	flags := user.freshCYBReview
	if flags == nil {
		flags = &cybReviewFlags{}
		if err := DB.Model(&User{}).Select("role", "created_at", "first_cyb_at", "cyb_request_filter", "cyb_codex_review",
			"cyb_request_filter_manual", "cyb_codex_review_manual").Where("id = ?", user.Id).Take(flags).Error; err != nil {
			return err
		}
	}
	state := flags.effective(time.Now().Unix(), common.NewUserReviewDays())
	common.SetContextKey(c, constant.ContextKeyCYBRequestFilter, state.RequestFilter)
	common.SetContextKey(c, constant.ContextKeyCYBCodexReview, state.CodexReview)
	return nil
}

// SetCYBReview sets one override or clears it when enabled is nil. The
// single update preserves operator choices during concurrent enrollment.
func SetCYBReview(userID int, field string, enabled *bool) error {
	if field != "cyb_request_filter" && field != "cyb_codex_review" {
		return gorm.ErrInvalidField
	}
	changes := map[string]any{field + "_manual": enabled != nil}
	if enabled != nil {
		changes[field] = *enabled
	} else {
		changes[field] = gorm.Expr("first_cyb_at > 0")
	}
	result := DB.Table("users").Where("id = ? AND deleted_at IS NULL AND role < ?", userID, common.RoleAdminUser).Updates(changes)
	if result.Error != nil || result.RowsAffected > 0 {
		return result.Error
	}
	// MySQL may report zero affected rows for an idempotent write.
	var count int64
	if err := DB.Model(&User{}).Where("id = ? AND role < ?", userID, common.RoleAdminUser).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func firstCYBReviewUpdates(at any) map[string]any {
	return map[string]any{
		"first_cyb_at":       at,
		"cyb_request_filter": gorm.Expr("CASE WHEN cyb_request_filter_manual THEN cyb_request_filter ELSE ? END", true),
		"cyb_codex_review":   gorm.Expr("CASE WHEN cyb_codex_review_manual THEN cyb_codex_review ELSE ? END", true),
	}
}

func backfillCYBReview() error {
	decisions := DB.Model(&CodexPolicyDecision{}).Where("reason_code = ? AND action = ?", CodexPolicyReasonUpstreamCyberPolicy, "block")
	first := decisions.Session(&gorm.Session{}).Select("MIN(created_at)").Where("user_id = users.id")
	return DB.Table("users").Where("first_cyb_at = 0 AND role < ? AND id IN (?)", common.RoleAdminUser, decisions.Session(&gorm.Session{}).Select("user_id")).
		Updates(firstCYBReviewUpdates(first)).Error
}
