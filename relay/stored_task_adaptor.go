package relay

import (
	"errors"
	"fmt"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/relay/channel"
	taskplugin "github.com/QuantumNous/new-api/relay/channel/task/jsplugin"
	"gorm.io/gorm"
)

// GetStoredTaskAdaptor pins polling and artifact access to the producer
// version. The master switch governs new requests. Already submitted tasks
// may still need their saved driver to finish and settle.
func GetStoredTaskAdaptor(task *model.Task) (channel.TaskAdaptor, error) {
	if task.PrivateData.Execution == nil || task.PrivateData.Execution.TaskPlugin == nil {
		return GetTaskAdaptor(task.Platform), nil
	}
	plugin, err := GetStoredTaskPlugin(task)
	if err != nil {
		return nil, err
	}
	return taskplugin.Bind(plugin), nil
}

func GetStoredTaskPlugin(task *model.Task) (*jsplugin.LoadedPlugin, error) {
	if task == nil || task.PrivateData.Execution == nil || task.PrivateData.Execution.TaskPlugin == nil {
		return nil, errors.New("task has no plugin snapshot")
	}
	snapshot := task.PrivateData.Execution.TaskPlugin
	if snapshot.Key != string(task.Platform) || snapshot.Version == "" {
		return nil, errors.New("invalid stored plugin identity")
	}
	if active, ok := jsplugin.DefaultRegistry.GetIgnoringMasterSwitch(snapshot.Key); ok && active.Meta.Version == snapshot.Version {
		_, digest := active.SourceSnapshot()
		if snapshot.SourceHash == "" || digest == snapshot.SourceHash {
			return active, nil
		}
	}
	var source string
	var err error
	if snapshot.SourceHash != "" {
		var archive model.TaskPluginSource
		err = model.DB.Where("hash = ?", snapshot.SourceHash).Take(&archive).Error
		source = string(archive.Source)
	} else {
		var row *model.TaskPlugin
		row, err = model.GetTaskPluginVersion(snapshot.Key, snapshot.Version)
		if err == nil {
			source = string(row.Source)
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			source, err = plugins.Source(snapshot.Key)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("load %s@%s: %w", snapshot.Key, snapshot.Version, err)
	}
	loaded, err := jsplugin.CompilePlugin(source, jsplugin.Options{Key: snapshot.Key})
	if err != nil {
		return nil, err
	}
	_, digest := loaded.SourceSnapshot()
	if loaded.Meta.Key != snapshot.Key || loaded.Meta.Version != snapshot.Version || snapshot.SourceHash != "" && digest != snapshot.SourceHash {
		return nil, fmt.Errorf("stored plugin %s@%s unavailable", snapshot.Key, snapshot.Version)
	}
	return loaded, nil
}
