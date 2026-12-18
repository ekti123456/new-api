package controller

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type cybReviewUserRow struct {
	*model.User
	model.CYBReview
}

func cybReviewUserRows(users []*model.User) []cybReviewUserRow {
	rows := make([]cybReviewUserRow, 0, len(users))
	now, days := time.Now().Unix(), common.NewUserReviewDays()
	for _, u := range users {
		rows = append(rows, cybReviewUserRow{u, u.CYBReviewAt(now, days)})
	}
	return rows
}

func UpdateCYBReview(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	var input struct {
		Field   string `json:"field"`
		Enabled *bool  `json:"enabled"`
		Reset   bool   `json:"reset"`
	}
	if err != nil || id <= 0 || c.ShouldBindJSON(&input) != nil ||
		(input.Enabled == nil && !input.Reset) || (input.Enabled != nil && input.Reset) {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "Invalid review setting"})
		return
	}
	err = model.SetCYBReview(id, input.Field, input.Enabled)
	if errors.Is(err, gorm.ErrInvalidField) {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "Invalid review setting"})
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusConflict, gin.H{"success": false, "message": "Review settings can only be changed for existing regular users"})
		return
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	var value any = "automatic"
	if input.Enabled != nil {
		value = *input.Enabled
	}
	recordManageAuditFor(c, id, "codex_policy.review", map[string]interface{}{input.Field: value})
	common.ApiSuccess(c, nil)
}
