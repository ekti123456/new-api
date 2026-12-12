package controller

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"net/http"
	"strconv"
)

type cybReviewUserRow struct {
	*model.User
	FirstCYBAt    int64 `json:"first_cyb_at"`
	RequestFilter bool  `json:"cyb_request_filter"`
	CodexReview   bool  `json:"cyb_codex_review"`
}

func cybReviewUserRows(users []*model.User) []cybReviewUserRow {
	rows := make([]cybReviewUserRow, 0, len(users))
	for _, u := range users {
		rows = append(rows, cybReviewUserRow{u, u.FirstCYBAt, u.CYBRequestFilter, u.CYBCodexReview})
	}
	return rows
}

func UpdateCYBReview(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	var input struct {
		Field   string `json:"field"`
		Enabled *bool  `json:"enabled"`
	}
	if err != nil || id <= 0 || c.ShouldBindJSON(&input) != nil || input.Enabled == nil || (input.Field != "cyb_request_filter" && input.Field != "cyb_codex_review") {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "Invalid review setting"})
		return
	}
	result := model.DB.Table("users").Where("id = ? AND deleted_at IS NULL AND role < ? AND first_cyb_at > 0", id, common.RoleAdminUser).Update(input.Field, *input.Enabled)
	if result.Error != nil {
		common.ApiError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		var count int64
		if err := model.DB.Model(&model.User{}).Where("id = ? AND role < ? AND first_cyb_at > 0", id, common.RoleAdminUser).Count(&count).Error; err != nil {
			common.ApiError(c, err)
			return
		}
		if count == 0 {
			c.JSON(409, gin.H{"success": false, "message": "User is not enrolled in CYB review"})
			return
		}
	}
	recordManageAuditFor(c, id, "codex_policy.review", map[string]interface{}{input.Field: *input.Enabled})
	common.ApiSuccess(c, nil)
}
