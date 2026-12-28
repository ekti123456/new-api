package controller

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func ListInstanceNetworks(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	rows, err := model.InstanceNetworks(ctx, time.Now())
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "message": "Network data unavailable"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": rows})
}

func UpdateInstanceNetworkPolicy(c *gin.Context) {
	var req struct {
		NodeName string `json:"node_name"`
		model.NetworkPolicy
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	if err != nil || common.Unmarshal(body, &req) != nil || req.NodeName == "" || len(req.NodeName) > 128 || !req.Valid() {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "Invalid network allowance"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 4*time.Second)
	defer cancel()
	view, err := model.SetInstanceNetworkPolicy(ctx, req.NodeName, req.NetworkPolicy, time.Now())
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "message": "Instance not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "message": "Failed to save network allowance"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": view})
}
