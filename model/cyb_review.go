package model

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type cybReviewFlags struct {
	RequestFilter bool `gorm:"column:cyb_request_filter"`
	CodexReview   bool `gorm:"column:cyb_codex_review"`
}

// Reuse a freshly read user, otherwise fetch only these two columns. A Redis
// snapshot must not pin an administrator's old decision on another replica.
func (user *UserBase) LoadCYBReview(c *gin.Context) error {
	flags := user.freshCYBReview
	if flags == nil {
		flags = &cybReviewFlags{}
		if err := DB.Model(&User{}).Select("cyb_request_filter", "cyb_codex_review").Where("id = ?", user.Id).Take(flags).Error; err != nil {
			return err
		}
	}
	common.SetContextKey(c, constant.ContextKeyCYBRequestFilter, flags.RequestFilter)
	common.SetContextKey(c, constant.ContextKeyCYBCodexReview, flags.CodexReview)
	return nil
}

func backfillCYBReview() error {
	decisions := DB.Model(&CodexPolicyDecision{}).Where("reason_code = ? AND action = ?", CodexPolicyReasonUpstreamCyberPolicy, "block")
	return DB.Table("users").Where("first_cyb_at = 0 AND role < ? AND id IN (?)", common.RoleAdminUser, decisions.Session(&gorm.Session{}).Select("user_id")).
		Updates(map[string]any{"first_cyb_at": decisions.Session(&gorm.Session{}).Select("MIN(created_at)").Where("user_id = users.id"), "cyb_request_filter": true, "cyb_codex_review": true}).Error
}
