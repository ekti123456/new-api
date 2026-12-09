package plugin_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relay"
	"github.com/QuantumNous/new-api/router"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const taskSource = `
export const meta={apiVersion:1,key:"preview-test",name:"Preview Test",author:{name:"Test"},version:"1.0.0",models:["preview-task-model"],fetchMode:"per_task"};
export function buildSubmitRequest(ctx){return {url:ctx.baseUrl+"/submit",method:"POST",body:{prompt:ctx.requestBody.prompt},action:"generate",model:"preview-task-model"}}
export function parseSubmitResponse(ctx,response){return {taskId:response.body.id,taskData:{accepted:true}}}
export function buildQueryRequest(ctx){return {url:ctx.baseUrl+"/result",method:"GET"}}
export function parseTaskResult(ctx,body){return {status:body.status,progress:"100%"}}
export function listArtifacts(){return [{key:"preview",type:"file",mimeType:"text/plain"}]}
export function buildContentRequest(ctx){return {url:ctx.baseUrl+"/artifact",method:ctx.clientRequest.method}}
`

func TestPluginInstallationThroughBillingAndPolling(t *testing.T) {
	var dsn string
	switch os.Getenv("TEST_TASK_DB_DIALECT") {
	case "mysql":
		dsn = os.Getenv("TEST_MYSQL_DSN")
		require.NotEmpty(t, dsn)
	case "postgres":
		dsn = os.Getenv("TEST_POSTGRES_DSN")
		require.NotEmpty(t, dsn)
	}
	t.Setenv("SQL_DSN", dsn)
	t.Setenv("LOG_SQL_DSN", "")
	common.SQLitePath = filepath.Join(t.TempDir(), "plugin.db")
	common.IsMasterNode = true
	common.RedisEnabled = false
	common.MemoryCacheEnabled = false
	common.BatchUpdateEnabled = false
	common.LogConsumeEnabled = true
	constant.MaxRequestBodyMB = 8
	constant.TaskQueryLimit = 100
	require.NoError(t, i18n.Init())
	ratio_setting.InitRatioSettings()
	service.InitHttpClient()
	require.NoError(t, model.InitDB())
	require.NoError(t, model.InitLogDB())
	require.NoError(t, authz.Init(model.DB))
	model.InitOptionMap()
	service.GetStoredTaskAdaptorFunc = func(task *model.Task) (service.TaskPollingAdaptor, error) { return relay.GetStoredTaskAdaptor(task) }
	service.GetTaskAdaptorFunc = func(platform constant.TaskPlatform) service.TaskPollingAdaptor { return relay.GetTaskAdaptor(platform) }
	var chats atomic.Int32
	var submits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/submit":
			fmt.Fprintf(w, `{"id":"provider-private-%d"}`, submits.Add(1))
		case "/chat":
			chats.Add(1)
			assert.Equal(t, "plugin-test-signature", r.Header.Get("X-Fixture-Signature"))
			fmt.Fprint(w, `{"id":"chat-test","object":"chat.completion","model":"preview-chat","choices":[{"index":0,"message":{"role":"assistant","content":"plugin ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
		case "/artifact":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "preview fixture")
		case "/result":
			fmt.Fprint(w, `{"status":"SUCCESS"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	adminKey := "0123456789abcdef0123456789abcdef"
	user := &model.User{Username: "plugin-test", AffCode: "roota11", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Quota: 100000, Group: "default", AccessToken: &adminKey}
	require.NoError(t, model.DB.Create(user).Error)
	key := &model.Token{UserId: user.Id, Name: "plugin-test", Key: "bbbb2222bbbb2222bbbb2222bbbb2222", Status: common.TokenStatusEnabled, UnlimitedQuota: true, ExpiredTime: -1, Group: "default"}
	require.NoError(t, model.DB.Create(key).Error)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	router.SetApiRouter(e)
	router.SetTaskRouter(e)
	router.SetRelayRouter(e)
	post := func(method, path, token string, body any) *httptest.ResponseRecorder {
		raw, err := common.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("New-Api-User", fmt.Sprint(user.Id))
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	assert.False(t, gjson.Get(post("GET", "/api/plugin/task", "", nil).Body.String(), "success").Bool())
	resp := post("POST", "/api/plugin/task", adminKey, gin.H{"source": taskSource})
	require.True(t, gjson.Get(resp.Body.String(), "success").Bool(), resp.Body.String())
	require.NoError(t, model.UpdateOption("TaskPluginEnabled", "true"))
	// A cold registry must recover an installed override from the database.
	require.NoError(t, jsplugin.DefaultRegistry.Unregister("preview-test"))
	controller.SyncTaskPluginsOnce()
	_, found := jsplugin.DefaultRegistry.Get("preview-test")
	require.True(t, found)
	require.NoError(t, model.UpdateOption("ModelPrice", `{"preview-task-model":0.01}`))
	cfg := `{"task_plugin_key":"preview-test"}`
	ch := &model.Channel{Type: constant.ChannelTypeTaskPlugin, Name: "plugin", Key: "mock", BaseURL: &upstream.URL, Models: "preview-task-model", Group: "default", Status: common.ChannelStatusEnabled, Setting: &cfg}
	require.NoError(t, ch.Insert())
	resp = post("POST", "/v1/tasks/preview-test", "sk-"+key.Key, gin.H{"model": "preview-task-model", "prompt": "draw"})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	id := gjson.Get(resp.Body.String(), "task_id").String()
	require.NotEmpty(t, id, resp.Body.String())
	assert.NotEqual(t, "provider-private-1", id)
	task, exists, err := model.GetByTaskId(user.Id, id)
	require.NoError(t, err)
	require.True(t, exists)
	require.NotNil(t, task.PrivateData.Execution)
	assert.Equal(t, "1.0.0", task.PrivateData.Execution.TaskPlugin.Version)
	require.Len(t, task.PrivateData.Execution.TaskPlugin.SourceHash, 64)
	assert.Equal(t, int32(1), submits.Load())
	next := strings.Replace(taskSource, "1.0.0", "2.0.0", 1)
	next = strings.Replace(next, "status:body.status", "status:'FAILURE'", 1)
	resp = post("POST", "/api/plugin/task", adminKey, gin.H{"source": next})
	require.True(t, gjson.Get(resp.Body.String(), "success").Bool(), resp.Body.String())
	resp = post("POST", "/api/plugin/task/preview-test/activate", adminKey, gin.H{"version": "2.0.0"})
	require.True(t, gjson.Get(resp.Body.String(), "success").Bool(), resp.Body.String())
	require.NoError(t, model.UpdateOption("TaskPluginEnabled", "false"))
	service.RunTaskPollingOnce(t.Context(), nil)
	service.RunTaskPollingOnce(t.Context(), nil)
	task, _, err = model.GetByTaskId(user.Id, id)
	require.NoError(t, err)
	require.EqualValues(t, model.TaskStatusSuccess, task.Status)
	var charged model.User
	require.NoError(t, model.DB.First(&charged, user.Id).Error)
	assert.Positive(t, task.Quota)
	assert.Equal(t, 100000-task.Quota, charged.Quota)
	assert.Equal(t, int32(1), submits.Load())
	resp = post("GET", "/v1/tasks/"+id+"/artifacts", "sk-"+key.Key, nil)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.Contains(t, resp.Body.String(), "preview")
	resp = post("GET", "/v1/tasks/"+id+"/artifacts/preview/content", "sk-"+key.Key, nil)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assert.Equal(t, "preview fixture", resp.Body.String())
	// Version two completes with failure. Both polling passes must leave the
	// account at its post-success balance with a single refund for this task.
	require.NoError(t, model.UpdateOption("TaskPluginEnabled", "true"))
	resp = post("POST", "/v1/tasks/preview-test", "sk-"+key.Key, gin.H{"model": "preview-task-model", "prompt": "fail"})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	failedID := gjson.Get(resp.Body.String(), "task_id").String()
	require.NotEmpty(t, failedID)
	service.RunTaskPollingOnce(t.Context(), nil)
	service.RunTaskPollingOnce(t.Context(), nil)
	failed, exists, err := model.GetByTaskId(user.Id, failedID)
	require.NoError(t, err)
	require.True(t, exists)
	require.EqualValues(t, model.TaskStatusFailure, failed.Status)
	require.NoError(t, model.DB.First(&charged, user.Id).Error)
	assert.Equal(t, 100000-task.Quota, charged.Quota)
	assert.Equal(t, int32(2), submits.Load())
	readonly := "readonly0123456789abcdef01234567"
	ordinary := &model.User{Username: "plugin-user", AffCode: "usera11", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AccessToken: &readonly, Group: "default"}
	require.NoError(t, model.DB.Create(ordinary).Error)
	req := httptest.NewRequest(http.MethodGet, "/api/plugin/task", nil)
	req.Header.Set("Authorization", "Bearer "+readonly)
	req.Header.Set("New-Api-User", fmt.Sprint(ordinary.Id))
	denied := httptest.NewRecorder()
	e.ServeHTTP(denied, req)
	assert.False(t, gjson.Get(denied.Body.String(), "success").Bool())
	logs := []model.Log{
		{UserId: user.Id, Type: model.LogTypeConsume, IsStream: true, RequestId: "plugin-e2e-stream", Other: `{"stream_status":{"status":"error","delivery":{"terminal_event":"response.failed"}}}`},
		{UserId: user.Id, Type: model.LogTypeConsume, IsStream: true, RequestId: "plugin-e2e-gone", Other: `{"stream_status":{"status":"error","end_reason":"client_gone"}}`},
		{UserId: user.Id, Type: model.LogTypeConsume, IsStream: true, RequestId: "plugin-e2e-legacy", Other: ""},
	}
	require.NoError(t, model.LOG_DB.Create(&logs).Error)
	rows, count, err := model.GetUserLogs(user.Id, model.LogTypeError, 0, 0, "", "", 0, 20, "", "plugin-e2e-stream", "")
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	require.Len(t, rows, 1)
	_, count, err = model.GetUserLogs(ordinary.Id, model.LogTypeError, 0, 0, "", "", 0, 20, "", "plugin-e2e-stream", "")
	require.NoError(t, err)
	require.Zero(t, count)
	_, count, err = model.GetUserLogs(user.Id, model.LogTypeError, 0, 0, "", "", 0, 20, "", "plugin-e2e-gone", "")
	require.NoError(t, err)
	require.Zero(t, count)
	const providerSource = `export const meta = {apiVersion:1,key:"preview-provider",name:"Provider",version:"1.0.0",author:{name:"Test"},relay:[{incoming_path:"/v1/chat/completions",upstream_path:"/chat"}]};
 export function signRequest(){return {headers:{"X-Fixture-Signature":"plugin-test-signature"}}}`
	const transformSource = `export const meta={apiVersion:1,key:"preview-policy",name:"Test policy",version:"1.0.0",author:{name:"Test"}};
 export function ingress(){return {action:"reject",code:"policy.fixture",message:"Rejected by fixture"}}`
	for _, source := range []string{providerSource, transformSource} {
		resp = post("POST", "/api/plugin/task", adminKey, gin.H{"source": source})
		require.True(t, gjson.Get(resp.Body.String(), "success").Bool(), resp.Body.String())
	}
	require.NoError(t, model.UpdateOption("ModelRatio", `{"preview-chat":1}`))
	providerCfg := `{"task_plugin_key":"preview-provider"}`
	provider := &model.Channel{Type: constant.ChannelTypeTaskPlugin, Name: "provider", Key: "fixture", BaseURL: &upstream.URL, Models: "preview-chat", Group: "default", Status: common.ChannelStatusEnabled, Setting: &providerCfg}
	require.NoError(t, provider.Insert())
	chatReq := gin.H{"model": "preview-chat", "messages": []gin.H{{"role": "user", "content": "hello"}}}
	resp = post("POST", "/v1/chat/completions", "sk-"+key.Key, chatReq)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.Equal(t, "plugin ok", gjson.Get(resp.Body.String(), "choices.0.message.content").String())
	resp = post("PUT", "/api/request_plugin/instances", adminKey, gin.H{"instances": []gin.H{{"id": "preview-policy-one", "name": "Fixture policy", "plugin": "preview-policy", "enabled": true, "global": true, "models": []string{"preview-chat"}}}})
	require.True(t, gjson.Get(resp.Body.String(), "success").Bool(), resp.Body.String())
	constant.ErrorLogEnabled = true
	resp = post("POST", "/v1/chat/completions", "sk-"+key.Key, chatReq)
	require.GreaterOrEqual(t, resp.Code, 400, resp.Body.String())
	require.Less(t, resp.Code, 500)
	assert.Equal(t, int32(1), chats.Load())
	var policyLogs []model.Log
	require.NoError(t, model.LOG_DB.Where("type = ? AND user_id = ?", model.LogTypeError, user.Id).Find(&policyLogs).Error)
	foundPolicy := false
	for _, row := range policyLogs {
		if gjson.Get(row.Other, "admin_info.request_plugins.0").Exists() {
			foundPolicy = true
		}
	}
	require.True(t, foundPolicy, "the rejected request has a diagnostic row")
	if os.Getenv("TEST_LEGACY_UPGRADE") == "1" {
		var legacy model.Task
		require.NoError(t, model.DB.Where("task_id = ?", "task_old_fixture").First(&legacy).Error)
		assert.Nil(t, legacy.PrivateData.Execution)
		assert.Equal(t, "old-upstream-id", legacy.PrivateData.UpstreamTaskID)
		var channel model.Channel
		require.NoError(t, model.DB.Where("name = ?", "old-channel-fixture").First(&channel).Error)
		assert.Equal(t, "pre-plugin-model", channel.Models)
	}
	// Two first installs of distinct versions must publish exactly one active row.
	saves := make(chan error, 2)
	start := make(chan struct{})
	for _, version := range []string{"1.0.0", "2.0.0"} {
		go func(v string) {
			<-start
			saves <- model.SaveTaskPlugin(&model.TaskPlugin{Key: "concurrent-fixture", Version: v, APIVersion: 1, Source: model.LongText(taskSource), SourceHash: v})
		}(version)
	}
	close(start)
	first, second := <-saves, <-saves
	require.NoError(t, first)
	require.NoError(t, second)
	var active int64
	require.NoError(t, model.DB.Model(&model.TaskPlugin{}).Where(&model.TaskPlugin{Key: "concurrent-fixture", Active: true}).Count(&active).Error)
	require.EqualValues(t, 1, active)
}
