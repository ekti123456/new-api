package helper

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBufferedProgressRequiresBoundSourceAndFreshData(t *testing.T) {
	const marker = ": keepalive\n: codex2api-buffered-progress-v1\n\n"
	for _, tc := range []struct {
		name           string
		bound, disable bool
		pulse          string
		renews         bool
	}{
		{"signed progress", true, false, marker, true},
		{"downstream pings disabled", true, true, marker, true},
		{"ordinary keepalive", true, false, ": keepalive\n\n", false},
		{"unknown sender", false, false, marker, false},
		{"similar marker", true, false, ": codex2api-buffered-progress-v1 extra\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			streamPingSettings(t, 0, 300)
			synctest.Test(t, func(t *testing.T) {
				in, out := io.Pipe()
				defer out.Close()
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				info := relaycommon.GenRelayInfoResponses(c, &dto.OpenAIResponsesRequest{})
				info.IsStream, info.DisablePing = true, tc.disable
				if tc.bound {
					info.CodexBilling = &relaycommon.CodexBillingObservation{}
				}
				start := time.Now()
				go StreamScannerWithUsage(c, &http.Response{Body: in}, info, func(data string, sr *StreamResult) {
					if err := StringData(c, data); err != nil {
						sr.Stop(err)
					}
				}, func(string) bool { return false })
				_, err := io.WriteString(out, "data: started\n\n")
				require.NoError(t, err)
				time.Sleep(4 * time.Minute)
				_, err = io.WriteString(out, tc.pulse)
				require.NoError(t, err)
				if tc.renews {
					time.Sleep(4 * time.Minute)
					_, err = io.WriteString(out, ": keepalive\n\n")
					require.NoError(t, err)
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				require.NotNil(t, info.StreamRead)
				assert.Equal(t, relaycommon.StreamEndReasonTimeout, info.StreamStatus.EndReason)
				assert.Equal(t, start.UnixMilli(), info.StreamRead.LastDataAt)
				assert.Equal(t, 1, info.ReceivedResponseCount)
				assert.NotContains(t, rec.Body.String(), "buffered-progress")
				if tc.renews {
					assert.Equal(t, start.Add(4*time.Minute).UnixMilli(), info.StreamRead.LastBufferedProgressAt)
					assert.Equal(t, (9 * time.Minute).Milliseconds(), info.StreamRead.ElapsedMS)
				} else {
					assert.Zero(t, info.StreamRead.LastBufferedProgressAt)
					assert.Equal(t, (5 * time.Minute).Milliseconds(), info.StreamRead.ElapsedMS)
				}
				if tc.disable {
					assert.Equal(t, "data: started\n\n", rec.Body.String())
				}
			})
		})
	}
}
