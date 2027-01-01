package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAlphaSearchOriginalDeviceCapture(t *testing.T) {
	// TokenAuth needs the dialect-specific token key column set by InitDB.
	previousDB, previousMaster, previousPath := model.DB, common.IsMasterNode, common.SQLitePath
	previousMain, previousLog, previousRedis := common.MainDatabaseType(), common.LogDatabaseType(), common.RedisEnabled
	t.Setenv("SQL_DSN", "")
	t.Setenv("LOG_SQL_DSN", "")
	common.IsMasterNode, common.SQLitePath, common.RedisEnabled = false, ":memory:", false
	t.Cleanup(func() {
		model.DB, common.IsMasterNode, common.SQLitePath = previousDB, previousMaster, previousPath
		common.SetMainDatabaseType(previousMain)
		common.SetLogDatabaseType(previousLog)
		common.RedisEnabled = previousRedis
	})
	require.NoError(t, model.InitDB())
	db, err := model.DB.DB()
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, model.DB.AutoMigrate(&model.User{}, &model.Token{}, &model.CodexPolicyDeviceBlock{}))
	user := createMiddlewarePATUser(t, "search-user", "search-dashboard")
	token := &model.Token{UserId: user.Id, Key: "searchfixture", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}
	require.NoError(t, model.DB.Create(token).Error)
	const id = "93fbeba1-f721-4ad7-aeca-d09ade763ffe"
	const other = "541f75f0-cc52-4976-a2b4-c63098149211"
	require.NoError(t, model.DB.Create(&model.CodexPolicyDeviceBlock{
		InstallationID: other, UserID: user.Id, DecisionID: "search-fixture", CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}).Error)
	common.OptionMapRWMutex.Lock()
	previous := common.OptionMap
	common.OptionMap = map[string]string{}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previous
		common.OptionMapRWMutex.Unlock()
	})

	const start = `{"model":"test-model","commands":{"search_query":[{"q":"test"}]}`
	const body = start + `,"client_metadata":{"x-codex-turn-metadata":"{\"installation_id\":\"` + id + `\"}"}}`
	for _, tc := range []struct {
		name, body, header, turn string
		disabled                 bool
		status                   int
		want                     string
	}{
		{"embedded metadata", body, "", "", false, 204, id},
		{"local enforcement disabled", body, "", "", true, 204, id},
		{"top level", start + `,"installation_id":"` + id + `"}`, "", "", false, 204, id},
		{"matching sources", body, strings.ToUpper(id), `{"installation_id":"` + id + `"}`, false, 204, id},
		{"header only", start + "}", id, "", false, 204, id},
		{"turn header only", start + "}", "", `{"installation_id":"` + id + `"}`, false, 204, id},
		{"no identity", start + "}", "", "", false, 204, ""},
		{"history is not evidence", start + `,"input":[{"installation_id":"` + id + `"}],"id":"` + id + `"}`, "", "", false, 204, ""},
		{"blocked original", start + `,"client_metadata":{"installation_id":"` + other + `"}}`, "", "", false, 403, ""},
		{"conflicting header", body, other, "", false, 400, ""},
		{"conflicting turn", body, "", `{"installation_id":"` + other + `"}`, true, 400, ""},
		{"duplicate conflict", start + `,"installation_id":"` + id + `","installation_id":"` + other + `"}`, "", "", false, 400, ""},
		{"invalid installation", start + `,"installation_id":"opaque"}`, "", "", false, 400, ""},
		{"nil UUID", start + `,"installation_id":"00000000-0000-0000-0000-000000000000"}`, "", "", false, 400, ""},
		{"truncated body", strings.TrimSuffix(body, "}"), id, "", false, 400, ""},
		{"truncated embedded metadata", start + `,"client_metadata":"{\"installation_id\":\"` + id + `\""}`, "", "", false, 400, ""},
		{"truncated turn header", start + "}", "", `{"installation_id":"` + id + `"`, false, 400, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CODEX2API_POLICY_IP_BLOCK_ENABLED", strconv.FormatBool(!tc.disabled))
			router := gin.New()
			var forwarded bool
			router.POST("/v1/alpha/search", func(c *gin.Context) {
				defer common.CleanupBodyStorage(c)
				c.Next()
			}, TokenAuth(), func(c *gin.Context) {
				forwarded = true
				assert.Equal(t, tc.want, c.GetString(common.CodexPolicyDeviceContextKey))
				raw, err := io.ReadAll(c.Request.Body)
				require.NoError(t, err)
				assert.Equal(t, tc.body, string(raw))
				c.Status(http.StatusNoContent)
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/alpha/search", strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+token.Key)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Session-Id", other)
			if tc.header != "" {
				req.Header.Set("X-Codex-Installation-Id", tc.header)
			}
			if tc.turn != "" {
				req.Header.Set("X-Codex-Turn-Metadata", tc.turn)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			assert.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Equal(t, tc.status == http.StatusNoContent, forwarded)
		})
	}
}
