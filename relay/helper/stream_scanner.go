package helper

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"

	"github.com/bytedance/gopkg/util/gopool"

	"github.com/gin-gonic/gin"
)

const (
	InitialScannerBufferSize    = 64 << 10  // 64KB (64*1024)
	DefaultMaxScannerBufferSize = 128 << 20 // 64MB (64*1024*1024) default SSE buffer size
	DefaultPingInterval         = 10 * time.Second
	// streamWriteTimeout bounds a single blocked write to a slow client so the
	// unconditional wg.Wait() in cleanup can always finish. Without it, a slow
	// but connected client (full TCP buffer, no server WriteTimeout) could hang
	// the handler forever.
	streamWriteTimeout = 30 * time.Second
	// One grace period for an in-flight usage event. Never extend it
	// for new deltas, heartbeats, or a second disconnect signal.
	streamUsageGrace = 30 * time.Second
)

func getScannerBufferSize() int {
	if constant.StreamScannerMaxBufferMB > 0 {
		return constant.StreamScannerMaxBufferMB << 20
	}
	return DefaultMaxScannerBufferSize
}

func NewStreamScanner(reader io.Reader, maxBytes ...int) *bufio.Scanner {
	limit := getScannerBufferSize()
	if len(maxBytes) > 0 && maxBytes[0] > 0 {
		limit = min(limit, maxBytes[0])
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, min(InitialScannerBufferSize, limit)), limit)
	return scanner
}

var codexSSEHeaders = [...]string{"OpenAI-Model", "X-Reasoning-Included", "X-Models-Etag", "X-Codex-Turn-State"}

// ClearCodexSSEHeaders drops transport state staged by an uncommitted
// attempt, even when the next channel omits one of the headers entirely.
func ClearCodexSSEHeaders(c *gin.Context) {
	for _, name := range codexSSEHeaders {
		c.Writer.Header().Del(name)
	}
}

func copyCodexSSEHeaders(c *gin.Context, resp *http.Response) {
	if c == nil || c.Writer == nil || resp == nil {
		return
	}
	// Codex reads these before consuming SSE: the actual model, reasoning
	// presence, model-list refresh signal, and the next request's turn state.
	for _, name := range codexSSEHeaders {
		values := resp.Header.Values(name)
		if !service.ShouldCopyUpstreamHeader(c, name, values) {
			continue
		}
		for _, value := range values {
			if value != "" || name == "X-Reasoning-Included" {
				c.Writer.Header().Add(name, value)
			}
		}
	}
}

// BeginStreamWrite bounds a single write, including its flush. Defer the
// returned cleanup while holding the writer lock. An armed HTTP/2 write
// timer resets even an idle, healthy stream during long reasoning pauses.
func BeginStreamWrite(c *gin.Context) func() {
	if c == nil || c.Writer == nil {
		return func() {}
	}
	controller := http.NewResponseController(c.Writer)
	if err := controller.SetWriteDeadline(time.Now().Add(streamWriteTimeout)); err != nil {
		return func() {}
	}
	return func() { _ = controller.SetWriteDeadline(time.Time{}) }
}

func StreamScannerHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo, dataHandler func(data string, sr *StreamResult)) {
	scanStream(c, resp, info, dataHandler, nil, 0)
}

// StreamScannerWithUsage keeps the existing HTTP response open briefly after
// downstream disconnect. The two callbacks run serially on the same worker.
// readUsage must not write to the client and returns true on a terminal event.
func StreamScannerWithUsage(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo, dataHandler func(string, *StreamResult), readUsage func(string) bool, missed ...func(string, string)) {
	scanStream(c, resp, info, dataHandler, readUsage, streamUsageGrace, missed...)
}

func scanStream(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo, dataHandler func(string, *StreamResult), readUsage func(string) bool, grace time.Duration, missed ...func(string, string)) {
	if resp == nil || dataHandler == nil {
		return
	}

	info.BeginHTTPStreamAttempt()
	started := time.Now()

	ctx, cancel := context.WithCancel(context.Background())
	clientCtx := c.Request.Context()
	var clientGone context.CancelFunc
	if readUsage != nil {
		clientCtx, clientGone = context.WithCancel(clientCtx)
		defer clientGone()
	}

	streamingTimeout := time.Duration(constant.StreamingTimeout) * time.Second
	observed := relaycommon.StreamReadEvidence{ProtocolMajor: resp.ProtoMajor, IdleLimitMS: streamingTimeout.Milliseconds()}

	var (
		stopChan    = make(chan bool, 3) // 增加缓冲区避免阻塞
		scanner     = NewOpenAIEventScanner(resp.Body)
		idle        = time.NewTimer(streamingTimeout)
		wg          sync.WaitGroup // 用于等待所有 goroutine 退出
		cleanupOnce sync.Once
		stopOnce    sync.Once
	)

	stop := func() {
		stopOnce.Do(func() {
			close(stopChan)
		})
	}

	heartbeat := newStreamHeartbeat(info)
	scanner.keepalive = heartbeat.upstream
	// CodexBilling is attached only after matching the current request,
	// user, channel and bound destination. Forwarding pings is optional
	// and independent of whether upstream work is still advancing.
	if info.IsOpenAIEventStream() && info.CodexBilling != nil {
		scanner.onBufferedProgress = func() {
			idle.Reset(streamingTimeout)
			observed.LastBufferedProgressAt = observed.LastLineAt
		}
	}

	logger.LogDebug(c, "relay timeout seconds: %d", common.RelayTimeout)
	logger.LogDebug(c, "relay max idle conns: %d", common.RelayMaxIdleConns)
	logger.LogDebug(c, "relay max idle conns per host: %d", common.RelayMaxIdleConnsPerHost)
	logger.LogDebug(c, "streaming timeout seconds: %d", int64(streamingTimeout.Seconds()))
	logger.LogDebug(c, "ping interval seconds: %d", int64(heartbeat.interval.Seconds()))

	cleanup := func() {
		cleanupOnce.Do(func() {
			cancel()
			stop()
			if resp.Body != nil {
				_ = resp.Body.Close()
			}

			wg.Wait()
			idle.Stop()
		})
	}
	// Ensure gin.Context is not returned to Gin's pool while any stream goroutine can still use it.
	defer cleanup()

	scanner.jsonEvents = readUsage != nil
	scanner.onLine = func() bool {
		select {
		case <-stopChan:
			return false
		default:
			observed.LastLineAt = time.Now().UnixMilli()
			return true
		}
	}
	copyCodexSSEHeaders(c, resp)
	SetEventStreamHeaders(c)

	ctx = context.WithValue(ctx, "stop_chan", stopChan)

	dataChan := make(chan streamFrame, 10)
	wg.Add(1)
	gopool.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				logger.LogError(c, fmt.Sprintf("data handler goroutine panic: %v", r))
				info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonPanic, fmt.Errorf("handler panic: %v", r))
			}
			stop()
			wg.Done()
		}()
		sr := newStreamResult(info.StreamStatus)
		sr.clientGone = clientGone
		defer heartbeat.stop()
		trackWrites := heartbeat.interval > 0 || heartbeat.upstream != nil
		for {
			var frame streamFrame
			var haveData, upstreamPulse bool
			select {
			case frame, haveData = <-dataChan:
				if !haveData {
					return
				}
			case <-heartbeat.upstream:
				upstreamPulse = true
			case <-heartbeat.due:
			}
			if !haveData {
				select {
				case <-stopChan:
					continue
				default:
				}
				if ctx.Err() != nil || clientCtx.Err() != nil || info.StreamStatus.DeliverySnapshot().TerminalEvent != "" {
					continue
				}
				if err := heartbeat.send(c, upstreamPulse); err != nil {
					info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonPingFail, err)
					if clientGone == nil {
						return
					}
					clientGone()
				}
				continue
			}
			data := frame.Data
			if readUsage != nil && clientCtx.Err() != nil {
				info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonClientGone, clientCtx.Err())
				info.StreamStatus.BeginUsageDrain()
				// Observe original types before normalization can hide a
				// disagreement between the SSE name and the JSON payload.
				if len(missed) != 0 && missed[0] != nil {
					missed[0](frame.Name, data)
				}
				if readUsage(NormalizeOpenAIEvent(frame.Name, data)) {
					return
				}
				continue
			}
			sr.reset()
			sr.EventName = frame.Name
			var before int
			if trackWrites {
				before = max(0, c.Writer.Size())
			}
			func() {
				defer BeginStreamWrite(c)()
				dataHandler(data, sr)
			}()
			if sr.IsStopped() {
				return
			}
			// A parsed frame may be filtered, buffered, or usage-only. Only
			// bytes actually written to the client reset downstream idleness.
			if trackWrites && c.Writer.Size() > before && clientCtx.Err() == nil {
				heartbeat.wrote()
			}
		}
	})

	// Scanner goroutine with improved error handling
	wg.Add(1)
	common.RelayCtxGo(ctx, func() {
		defer func() {
			close(dataChan)
			if r := recover(); r != nil {
				logger.LogError(c, fmt.Sprintf("scanner goroutine panic: %v", r))
				info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonPanic, fmt.Errorf("scanner panic: %v", r))
			}
			stop()
			logger.LogDebug(c, "scanner goroutine exited")
			wg.Done()
		}()

		for scanner.Scan() {
			// 检查是否需要停止
			select {
			case <-stopChan:
				return
			case <-ctx.Done():
				return
			default:
			}

			if scanner.Text() != "[DONE]" {
				// Keep the timer running through comments, blank lines,
				// unfinished events and explicit transport heartbeats.
				if !scanner.frame.isHeartbeat() {
					idle.Reset(streamingTimeout)
					observed.LastDataAt = observed.LastLineAt
					info.SetFirstResponseTime()
					info.ReceivedResponseCount++
				}

				select {
				case dataChan <- scanner.frame:
				case <-ctx.Done():
					return
				case <-stopChan:
					return
				}
			} else {
				info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
				logger.LogDebug(c, "received [DONE], stopping scanner")
				return
			}
		}

		if err := scanner.Err(); err != nil {
			if err != io.EOF {
				// Closing the upstream body is part of normal cleanup after the
				// handler has already chosen a terminal state. Do not report that
				// intentional close as a second scanner failure.
				select {
				case <-ctx.Done():
					return
				case <-stopChan:
					return
				default:
				}
				logger.LogError(c, "scanner error: "+err.Error())
				info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonScannerErr, err)
			}
		}
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonEOF, nil)
	})

	var drainEnd string
	// 主循环等待完成或超时
	select {
	case <-idle.C:
		drainEnd = "idle"
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonTimeout, nil)
	case <-stopChan:
		// EndReason already set by the goroutine that triggered stopChan
	case <-clientCtx.Done():
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonClientGone, clientCtx.Err())
		delivery := info.StreamStatus.DeliverySnapshot()
		if readUsage != nil && delivery.TerminalEvent == "" && delivery.UsageSource != "upstream" {
			info.StreamStatus.BeginUsageDrain()
			timer := time.NewTimer(grace)
			select {
			case <-stopChan:
			case <-idle.C:
				drainEnd = "idle"
			case <-timer.C:
				drainEnd = "deadline"
			}
			timer.Stop()
		}
	}

	cleanup()
	// EOF/[DONE] can race client cancellation while the worker flushes a
	// buffered event. Keep the disconnect fact even when EOF won the select.
	if readUsage != nil && clientCtx.Err() != nil {
		info.StreamStatus.FinishHTTPDisconnect(clientCtx.Err())
		info.StreamStatus.FinishUsageDrain(grace, drainEnd)
	}
	// Preserve the transport evidence even if an already delivered terminal wins.
	finishStreamRead(c.Request.Context(), info, observed, started)
	info.StreamStatus.ConfirmHTTPCompletion()
	if info.StreamStatus.IsNormalEnd() && !info.StreamStatus.HasErrors() {
		logger.LogInfo(c, fmt.Sprintf("stream ended: %s", info.StreamStatus.Summary()))
	} else {
		logger.LogError(c, fmt.Sprintf("stream ended: %s, received=%d", info.StreamStatus.Summary(), info.ReceivedResponseCount))
	}
}
