package jsplugin

import (
	"errors"
	"net/http"

	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	runtime "github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
)

func (a *BoundAdaptor) SourceSnapshot() (string, string) { return a.plugin.SourceSnapshot() }

// BoundAdaptor carries the stored task and response through the fork's two-step
// polling interface. A poll worker owns its adaptor for one channel at a time.
type BoundAdaptor struct {
	*TaskAdaptor
	Receipt      *channel.TaskSubmitResponse
	Meta         runtime.Meta
	pollTask     *model.Task
	pollResponse *http.Response
}

func Bind(plugin *runtime.LoadedPlugin) *BoundAdaptor {
	return &BoundAdaptor{TaskAdaptor: New(plugin), Meta: plugin.Meta}
}

func (a *BoundAdaptor) DoResponse(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (string, []byte, *dto.TaskError) {
	submitted, err := a.ParseResponse(c, resp, info)
	if err != nil {
		return "", nil, err
	}
	a.Receipt = submitted
	return submitted.UpstreamTaskID, submitted.TaskData, nil
}

func (a *BoundAdaptor) FetchTask(baseURL, key string, body map[string]any, proxy string) (resp *http.Response, err error) {
	a.pollTask, _ = body["task"].(*model.Task)
	if a.pollTask == nil {
		return nil, errors.New("plugin polling requires the stored task")
	}
	if a.FetchMode() == "batch" {
		resp, err = a.FetchBatchTasks(baseURL, key, []*model.Task{a.pollTask}, proxy)
	} else {
		resp, err = a.TaskAdaptor.FetchTask(baseURL, key, a.pollTask, proxy)
	}
	a.pollResponse = resp
	return
}

func (a *BoundAdaptor) ParseTaskResult(body []byte) (*relaycommon.TaskInfo, error) {
	if a.pollTask == nil || a.pollResponse == nil {
		return nil, errors.New("missing task poll context")
	}
	if a.FetchMode() != "batch" {
		return a.TaskAdaptor.ParseTaskResult(a.pollTask, a.pollResponse, body)
	}
	rows, err := a.ParseBatchResult([]*model.Task{a.pollTask}, a.pollResponse, body)
	if err != nil {
		return nil, err
	}
	row := rows[a.pollTask.GetUpstreamTaskID()]
	if row == nil {
		return nil, errors.New("plugin batch response omitted the task")
	}
	return &row.TaskInfo, nil
}
