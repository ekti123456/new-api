package controller

import (
	"bytes"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type emailResult struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    string `json:"data"`
}

func setupEmailNodes(t *testing.T) (*gorm.DB, *gorm.DB) {
	t.Helper()
	oldDB, oldLog, oldRedis, oldSite := model.DB, model.LOG_DB, common.RedisEnabled, system_setting.ServerAddress
	common.RedisEnabled = false
	system_setting.ServerAddress = "https://gateway.example/"
	t.Cleanup(func() {
		model.DB, model.LOG_DB, common.RedisEnabled, system_setting.ServerAddress = oldDB, oldLog, oldRedis, oldSite
	})
	path := filepath.Join(t.TempDir(), "mail-test.db")
	open := func() *gorm.DB {
		db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
		require.NoError(t, err)
		raw, err := db.DB()
		require.NoError(t, err)
		raw.SetMaxOpenConns(1)
		t.Cleanup(func() { require.NoError(t, raw.Close()) })
		return db
	}
	a, b := open(), open()
	require.NoError(t, a.AutoMigrate(&model.User{}, &model.UserSession{}, &model.AuthFlow{}, &model.Log{}))
	model.DB, model.LOG_DB = a, a
	return a, b
}

func mailCall(t *testing.T, req *http.Request, handler gin.HandlerFunc) emailResult {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	handler(c)
	require.Equal(t, http.StatusOK, w.Code)
	var response emailResult
	require.NoError(t, common.Unmarshal(w.Body.Bytes(), &response))
	return response
}

func TestCrossNodeResetEmailToConfirmation(t *testing.T) {
	a, b := setupEmailNodes(t)
	const address = "example+alias@example.com"
	u := model.User{Username: "example", Email: address, AffCode: "mail-example", Password: "old", AuthVersion: 1, Status: common.UserStatusEnabled}
	require.NoError(t, a.Create(&u).Error)
	send := func(email string, fail bool) (emailResult, string) {
		model.DB = a
		var token string
		resp := mailCall(t, httptest.NewRequest("GET", "/api/reset_password?email="+url.QueryEscape(email), nil), func(c *gin.Context) {
			sendPasswordResetEmail(c, func(subject, to, body string) error {
				require.Equal(t, address, to)
				parts := regexp.MustCompile("href='([^']+)'").FindStringSubmatch(body)
				require.Len(t, parts, 2)
				link, err := url.Parse(html.UnescapeString(parts[1]))
				require.NoError(t, err)
				require.Equal(t, "gateway.example", link.Host)
				require.Equal(t, "/user/reset", link.Path)
				require.Equal(t, address, link.Query().Get("email"))
				token = link.Query().Get("token")
				require.NotEmpty(t, token)
				if fail {
					return errors.New("local mail rejected")
				}
				return nil
			})
			require.Equal(t, "no-store", c.Writer.Header().Get("Cache-Control"))
		})
		return resp, token
	}
	confirm := func(email, token string) emailResult {
		model.DB = b
		data, err := common.Marshal(PasswordResetRequest{Email: email, Token: token})
		require.NoError(t, err)
		return mailCall(t, httptest.NewRequest("POST", "/api/user/reset", bytes.NewReader(data)), ResetPassword)
	}
	unknown, noToken := send("missing@example.com", false)
	require.Empty(t, noToken)
	rejected, cancelled := send(address, true)
	require.Equal(t, unknown, rejected)
	require.False(t, confirm(address, cancelled).Success)
	resp, prior := send(address, false)
	require.True(t, resp.Success)
	require.Equal(t, unknown, resp)
	_, current := send(address, false)
	require.False(t, confirm(address, prior).Success)
	require.False(t, confirm("another@example.com", current).Success)
	finished := confirm(strings.ToUpper(address), current)
	require.True(t, finished.Success)
	require.NotEmpty(t, finished.Data)
	var changed model.User
	require.NoError(t, a.First(&changed, u.Id).Error)
	assert.True(t, common.ValidatePasswordAndHash(finished.Data, changed.Password))
	assert.Greater(t, changed.AuthVersion, u.AuthVersion)
	again := confirm(address, current)
	assert.False(t, again.Success)
	assert.NotEmpty(t, again.Message)
	assert.Empty(t, again.Data)
	var flows []model.AuthFlow
	require.NoError(t, a.Find(&flows).Error)
	for _, f := range flows {
		assert.NotContains(t, f.Payload, address)
		assert.NotEqual(t, current, f.TokenHash)
	}
}

func TestEmailVerificationAcrossNodes(t *testing.T) {
	a, b := setupEmailNodes(t)
	alias, domain := common.EmailAliasRestrictionEnabled, common.EmailDomainRestrictionEnabled
	common.EmailAliasRestrictionEnabled, common.EmailDomainRestrictionEnabled = false, false
	t.Cleanup(func() { common.EmailAliasRestrictionEnabled, common.EmailDomainRestrictionEnabled = alias, domain })
	const address = "bind@example.com"
	user := model.User{Username: "bind", AffCode: "bind-test", Password: "unchanged", AuthVersion: 1, Status: common.UserStatusEnabled}
	require.NoError(t, a.Create(&user).Error)
	var code string
	response := mailCall(t, httptest.NewRequest("GET", "/api/verification?email="+url.QueryEscape(address), nil), func(c *gin.Context) {
		sendEmailVerification(c, func(_, to, body string) error {
			require.Equal(t, address, to)
			parts := regexp.MustCompile("<strong>([0-9a-f]{6})</strong>").FindStringSubmatch(body)
			require.Len(t, parts, 2)
			code = parts[1]
			return nil
		})
	})
	require.True(t, response.Success)
	model.DB = b
	require.NoError(t, model.CheckEmailVerification(address, code))
	data, err := common.Marshal(emailBindRequest{Email: address, Code: code})
	require.NoError(t, err)
	bind := func() emailResult {
		return mailCall(t, httptest.NewRequest("POST", "/api/oauth/email/bind", bytes.NewReader(data)), func(c *gin.Context) { c.Set("id", user.Id); EmailBind(c) })
	}
	require.True(t, bind().Success)
	require.False(t, bind().Success)
	var stored model.User
	require.NoError(t, a.First(&stored, user.Id).Error)
	require.Equal(t, address, stored.Email)
}
