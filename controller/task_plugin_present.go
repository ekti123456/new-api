package controller

import (
	"fmt"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"net/http"

	"github.com/QuantumNous/new-api/middleware"
)

func presentBoundPluginTask(c *gin.Context, task *model.Task) {
	if pinnedValue, exists := c.Get(jsplugin.ContextKeyPinnedRoute); exists {
		if pinned, ok := pinnedValue.(jsplugin.PinnedRoute); ok && pinned.Plugin != nil && pinned.Route.Render != "" {
			view, err := service.BuildTaskPluginView(task)
			requestValue, _ := c.Get(jsplugin.ContextKeyRouteRequest)
			requestContext, _ := requestValue.(jsplugin.RouteRequestContext)
			if err == nil {
				viewValue, valueErr := taskPluginProtocolJSONValue(view)
				if valueErr == nil {
					if body, callErr := pinned.Plugin.Engine.CallPath(c.Request.Context(), "native", []string{pinned.Route.Render}, requestContext.JSValue(), viewValue); callErr == nil {
						if replyErr := middleware.WriteNativeReply(c, http.StatusOK, body); replyErr == nil {
							return
						} else {
							logger.LogError(c, fmt.Sprintf("task plugin native submit presenter failed: %s", replyErr.Error()))
						}
					} else {
						logger.LogError(c, fmt.Sprintf("task plugin native submit presenter failed: %s", callErr.Error()))
					}
				} else {
					logger.LogError(c, fmt.Sprintf("encode task plugin native submit view failed: %s", valueErr.Error()))
				}
			} else {
				logger.LogError(c, fmt.Sprintf("build task plugin native submit view failed: %s", err.Error()))
			}
		}
	}
	if pinned, ok := c.Get(jsplugin.ContextKeyPinnedEndpoint); ok {
		if endpoint, ok := pinned.(jsplugin.PinnedEndpoint); ok && endpoint.Protocol == "openai_video" && endpoint.Operation.Name == "create" {
			c.JSON(http.StatusOK, task.ToOpenAIVideo())
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"id": task.TaskID, "task_id": task.TaskID, "model": task.Properties.OriginModelName, "status": task.Status, "created_at": task.CreatedAt})
}
