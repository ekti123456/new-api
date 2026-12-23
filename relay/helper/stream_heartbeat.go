package helper

import (
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
)

const (
	codexKeepalive = ": keepalive"
	// Codex2 sends on a 10s cadence independent of the last content frame.
	// Suppress bursts without skipping an entire extra interval after a write.
	minKeepaliveIdle = 2 * time.Second
)

// Only the data worker writes to the client. Upstream comments and optional
// local pings share its last successful write, never the upstream read timer.
type streamHeartbeat struct {
	upstream  chan struct{}
	interval  time.Duration
	timer     *time.Timer
	due       <-chan time.Time
	lastWrite time.Time
}

func newStreamHeartbeat(info *relaycommon.RelayInfo) streamHeartbeat {
	var h streamHeartbeat
	if info.DisablePing {
		return h
	}
	settings := operation_setting.GetGeneralSetting()
	if settings.PingIntervalEnabled {
		h.interval = time.Duration(settings.PingIntervalSeconds) * time.Second
		if h.interval <= 0 {
			h.interval = DefaultPingInterval
		}
	}
	// The Codex2 observer is scoped to the current request and bound
	// destination. Forwarding an existing pulse does not start a local timer.
	if info.IsOpenAIEventStream() && info.CodexBilling != nil {
		h.upstream = make(chan struct{}, 1)
	}
	return h
}

func (h *streamHeartbeat) stop() {
	if h.timer != nil {
		h.timer.Stop()
	}
}

func (h *streamHeartbeat) wrote() {
	h.lastWrite = time.Now()
	// Do not reset a timer for every token. On expiry we check how much
	// idle time is still missing, including any intervening upstream pulse.
	if h.interval > 0 && h.timer == nil {
		h.timer = time.NewTimer(h.interval)
		h.due = h.timer.C
	}
}

func (h *streamHeartbeat) send(c *gin.Context, upstream bool) error {
	idle := time.Since(h.lastWrite)
	if upstream {
		if h.lastWrite.IsZero() || idle < minKeepaliveIdle {
			return nil
		}
	} else if remaining := h.interval - idle; remaining > 0 {
		h.timer.Reset(remaining)
		return nil
	}

	defer BeginStreamWrite(c)()
	var err error
	if upstream {
		err = writeStreamComment(c, codexKeepalive+"\n\n")
	} else {
		err = PingData(c)
	}
	if err != nil {
		return err
	}
	h.lastWrite = time.Now()
	if h.timer != nil {
		h.timer.Reset(h.interval)
	}
	return nil
}
