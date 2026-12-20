package mediainput

import (
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

const DisabledCode types.ErrorCode = "audio_video_input_disabled"
const checkedBodyKey = "checked_audio_video_input_storage"

// DisabledError is local and must never trigger a retry on another channel.
func DisabledError(c *gin.Context) *types.NewAPIError {
	return types.NewErrorWithStatusCode(errors.New(common.TranslateMessage(c, i18n.MsgAudioVideoInputDisabled)), DisabledCode, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
}

// Check runs after channel selection, including retries. A plugin that replaces
// the stored request gets a new check. The body is never modified or logged.
func Check(c *gin.Context) *types.NewAPIError {
	setting, _ := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting)
	if !setting.DisableAudioVideoInput || c.Request == nil || c.Request.Method != http.MethodPost {
		return nil
	}
	route := strings.TrimSuffix(c.Request.URL.Path, "/")
	if route == "/v1/audio/transcriptions" || route == "/v1/audio/translations" || mediaType(c.ContentType()) {
		return DisabledError(c)
	}
	if previous, ok := c.Get(checkedBodyKey); ok {
		if current, _ := c.Get(common.KeyBodyStorage); current == previous {
			return nil
		}
	}
	body, err := common.GetBodyStorage(c)
	if err == nil {
		task := c.GetInt("relay_mode") == relayconstant.RelayModeVideoSubmit || strings.HasPrefix(route, "/v1/tasks/")
		var blocked bool
		blocked, err = checkBody(body, c.GetHeader("Content-Type"), task)
		if blocked {
			return DisabledError(c)
		}
		if err == nil {
			c.Request.Body = io.NopCloser(body)
			c.Set(checkedBodyKey, body)
			return nil
		}
	}
	status := http.StatusBadRequest
	if common.IsRequestBodyTooLargeError(err) {
		status = http.StatusRequestEntityTooLarge
	}
	return types.NewErrorWithStatusCode(errors.New("Cannot read request body"), types.ErrorCodeReadRequestBodyFailed, status, types.ErrOptionWithSkipRetry())
}

// CheckRealtime inspects client events received after the HTTP upgrade.
func CheckRealtime(c *gin.Context, body []byte) *types.NewAPIError {
	if hasMediaJSON(body, false) {
		return DisabledError(c)
	}
	return nil
}

func checkBody(body common.BodyStorage, contentType string, task bool) (bool, error) {
	media, params, _ := mime.ParseMediaType(contentType)
	if media == "multipart/form-data" {
		blocked, err := checkMultipart(multipart.NewReader(body, params["boundary"]), task)
		if _, seekErr := body.Seek(0, io.SeekStart); err == nil {
			err = seekErr
		}
		return blocked, err
	}
	raw, err := body.Bytes()
	if err != nil {
		return false, err
	}
	if media == "application/x-www-form-urlencoded" {
		values, err := url.ParseQuery(string(raw))
		if err != nil {
			return false, err
		}
		for key, fields := range values {
			for _, value := range fields {
				if formField(strings.ToLower(key), value, task) {
					return true, nil
				}
			}
		}
		return false, nil
	}
	return hasMediaJSON(raw, task), nil
}

func formField(key, value string, task bool) bool {
	if mediaField(key) {
		return value != ""
	}
	switch key {
	case "file", "file_data", "file_url", "file_uri", "input_reference", "filename", "audio", "video":
		return mediaFile(value)
	case "input", "messages", "contents", "content", "parts", "attachments":
		return hasMediaJSON([]byte(value), task)
	case "metadata":
		return task && hasMediaJSON([]byte(value), true)
	}
	return false
}

func sniffMedia(reader io.Reader) (bool, error) {
	var header [512]byte
	n, err := io.ReadFull(reader, header[:])
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = nil
	}
	return mediaType(http.DetectContentType(header[:n])), err
}

func checkMultipart(reader *multipart.Reader, task bool) (bool, error) {
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		key := strings.ToLower(part.FormName())
		if mediaType(part.Header.Get("Content-Type")) || mediaFile(part.FileName()) || mediaField(key) {
			return true, nil
		}
		if part.FileName() != "" {
			// A file may be sent as application/octet-stream with no extension.
			if blocked, err := sniffMedia(part); blocked || err != nil {
				return blocked, err
			}
			continue
		}
		switch key {
		case "file", "file_data", "file_url", "file_uri", "input_reference", "filename", "audio", "video",
			"input", "messages", "contents", "content", "parts", "attachments", "metadata":
			data, err := io.ReadAll(part)
			if err != nil {
				return false, err
			}
			if formField(key, string(data), task) {
				return true, nil
			}
		}
	}
}
