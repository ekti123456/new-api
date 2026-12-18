package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestTaskLogPathsRespectScopeAndFilters(t *testing.T) {
	previous, redis, driver := model.DB, common.RedisEnabled, common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() {
		model.DB = previous
		common.RedisEnabled = redis
		common.SetMainDatabaseType(driver)
		_ = conn.Close()
	})
	model.DB = db
	common.RedisEnabled = false
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Task{}))
	for _, account := range []struct {
		name string
		role int
	}{{"member", common.RoleCommonUser}, {"admin", common.RoleAdminUser}} {
		user := model.User{Username: account.name, Role: account.role, Status: common.UserStatusEnabled, AffCode: account.name, AccessToken: common.GetPointer("task-log-" + account.name)}
		require.NoError(t, db.Create(&user).Error)
		require.NoError(t, db.Create(&model.Task{TaskID: "id-" + account.name, UserId: user.Id, Status: model.TaskStatusSuccess, SubmitTime: 101}).Error)
	}
	engine := gin.New()
	SetApiRouter(engine)
	get := func(path, identity string, status int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if identity != "" {
			req.Header.Set("Authorization", "Bearer task-log-"+identity)
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		require.Equal(t, status, w.Code, "%s %s", path, w.Body.String())
		return w.Body.String()
	}
	for _, url := range []string{"/api/task", "/api/task/"} {
		get(url, "", http.StatusUnauthorized)
		get(url, "member", http.StatusForbidden)
		data := get(url+"?p=1&page_size=20&task_id=id-admin", "admin", http.StatusOK)
		assert.Contains(t, data, "id-admin")
		assert.NotContains(t, data, "id-member")
	}
	data := get("/api/task/self?user_id=2", "member", http.StatusOK)
	assert.Contains(t, data, "id-member")
	assert.NotContains(t, data, "id-admin")
}
