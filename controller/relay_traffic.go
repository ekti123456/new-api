package controller

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

func GetRelayTraffic(c *gin.Context) {
	hours, e1 := strconv.Atoi(c.DefaultQuery("hours", "24"))
	page, e2 := strconv.Atoi(c.DefaultQuery("page", "1"))
	user, e3 := strconv.Atoi(c.DefaultQuery("user_id", "0"))
	group := c.DefaultQuery("group", "user")
	q := model.RelayTrafficQuery{Hours: hours, Page: page, Group: group, UserID: user, Username: strings.TrimSpace(c.Query("username")), AccessURL: strings.TrimSpace(c.Query("access_url"))}
	if e1 != nil || e2 != nil || e3 != nil || !q.Valid() {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "Invalid traffic query"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	result, err := model.GetRelayTraffic(ctx, q)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": "Traffic data unavailable"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": result})
}
