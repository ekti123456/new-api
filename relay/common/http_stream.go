package common

import (
	"context"
	"sync/atomic"
	"time"
)

// The request can be canceled while client.Do is still waiting for headers.
// The callback must never reference Gin's pooled context or the current
// attempt's StreamStatus. An uncommitted retry shares the downstream clock.
type httpStreamObservation struct {
	canceledAt   atomic.Int64
	firstWriteAt atomic.Int64
	written      atomic.Int64
}

func (info *RelayInfo) ObserveHTTPStream(ctx context.Context) func() {
	observation := &httpStreamObservation{}
	info.httpStream = observation
	stop := context.AfterFunc(ctx, func() {
		observation.canceledAt.Store(time.Now().UnixMilli())
	})
	return func() { stop() }
}

// Count bytes accepted by the local writer, including partial writes.
// This is neither a token count nor an acknowledgement from the client.
func (info *RelayInfo) RecordHTTPStreamWrite(n int) {
	o := info.httpStream
	if o == nil || n <= 0 {
		return
	}
	if o.firstWriteAt.Load() == 0 {
		o.firstWriteAt.CompareAndSwap(0, time.Now().UnixMilli())
	}
	o.written.Add(int64(n))
}

func (info *RelayInfo) BeginHTTPStreamAttempt() {
	info.StreamStatus = &StreamStatus{httpStream: info.httpStream}
	info.StreamRead = nil
}
