package router

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestTrafficRouteRootOnlyAndNoStore(t *testing.T) {
	old, kind, redis := model.DB, common.MainDatabaseType(), common.RedisEnabled
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	model.DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	common.RedisEnabled = false
	t.Cleanup(func() {
		model.DB, common.RedisEnabled = old, redis
		common.SetMainDatabaseType(kind)
		require.NoError(t, sqlDB.Close())
	})
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.RelayTrafficHour{}))
	for name, role := range map[string]int{"owner": common.RoleRootUser, "manager": common.RoleAdminUser, "member": common.RoleCommonUser} {
		token := "test-traffic-" + name
		u := model.User{Username: name, Password: "none", Role: role, Status: common.UserStatusEnabled, AuthVersion: 1, AccessToken: &token, Group: "default", AffCode: "traffic-" + name}
		require.NoError(t, db.Create(&u).Error)
		row := model.RelayTrafficHour{RelayTrafficKey: model.RelayTrafficKey{BucketTs: time.Now().Truncate(time.Hour).Unix(), UserID: u.Id, SessionTag: "0abb7192efae0dde125e0d4d"}, RelayTrafficTotals: model.RelayTrafficTotals{Requests: 1, ClientIn: 65540}}
		require.NoError(t, db.Create(&row).Error)
	}
	engine := gin.New()
	SetApiRouter(engine)
	for _, tc := range []struct {
		name   string
		status int
	}{{"", 401}, {"member", 403}, {"manager", 403}, {"owner", 200}} {
		r := httptest.NewRequest(http.MethodGet, "/api/data/relay-traffic?group=session&username=member", nil)
		if tc.name != "" {
			r.Header.Set("Authorization", "Bearer test-traffic-"+tc.name)
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		require.Equal(t, tc.status, w.Code)
		if w.Code != 200 {
			require.NotContains(t, w.Body.String(), "session_tag")
			continue
		}
		require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
		require.NotContains(t, w.Body.String(), "test-traffic-")
		var page struct {
			Data model.RelayTrafficPage `json:"data"`
		}
		require.NoError(t, common.Unmarshal(w.Body.Bytes(), &page))
		require.Len(t, page.Data.Items, 1)
		require.Equal(t, "member", page.Data.Items[0].Username)
		require.Equal(t, int64(65540), page.Data.Totals.ClientIn)
	}
}
