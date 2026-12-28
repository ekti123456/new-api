package router

import (
	"bytes"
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
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.RelayTrafficHour{}, &model.RelayURLHour{}, &model.SystemInstance{}, &model.InstanceNetwork{}, &model.UserNotification{}))
	now := time.Now()
	require.NoError(t, model.UpsertSystemInstance("local", nil, now.Unix(), now.Unix()))
	require.NoError(t, model.RecordInstanceNetwork(t.Context(), model.NetworkSample{Name: "local", At: now, StartedAt: 1, Epoch: "never-return-this", Counters: []model.InterfaceBytes{{Name: "eth0", Index: 1, Received: 4096, Sent: 2050}}}))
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
		for _, method := range []string{"GET", "PUT"} {
			payload := []byte(`{"node_name":"local","direction":"outbound","limit_bytes":2700000000000,"reset_day":25,"alert_percent":85,"carry_bytes":44}`)
			req := httptest.NewRequest(method, "/api/system-info/traffic", bytes.NewReader(payload))
			if tc.name != "" {
				req.Header.Set("Authorization", "Bearer test-traffic-"+tc.name)
			}
			resp := httptest.NewRecorder()
			engine.ServeHTTP(resp, req)
			require.Equal(t, tc.status, resp.Code, resp.Body.String())
			require.NotContains(t, resp.Body.String(), "never-return-this")
			if tc.status == 200 {
				require.Contains(t, resp.Header().Get("Cache-Control"), "no-store")
				require.Contains(t, resp.Body.String(), "eth0")
				if method == "PUT" {
					require.Contains(t, resp.Body.String(), `"limit_bytes":2700000000000`)
					require.Contains(t, resp.Body.String(), `"used_bytes":44`)
				}
			}
		}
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
