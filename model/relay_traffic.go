package model

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The primary database owns these aggregates, independently of request logs,
// billing records and the optional log database. A bucket ends on the UTC hour.
type RelayTrafficKey struct {
	BucketTs   int64  `gorm:"primaryKey;autoIncrement:false;index:idx_traffic_user_hour,priority:2" json:"bucket_ts"`
	UserID     int    `gorm:"primaryKey;autoIncrement:false;index:idx_traffic_user_hour,priority:1" json:"user_id"`
	SessionTag string `gorm:"primaryKey;size:24" json:"session_tag"`
}

type RelayTrafficTotals struct {
	Requests         int64 `json:"requests"`
	Failures         int64 `json:"failures"`
	WSRequests       int64 `json:"ws_requests"`
	ClientIn         int64 `json:"client_in"`
	UpstreamOut      int64 `json:"upstream_out"`
	UpstreamIn       int64 `json:"upstream_in"`
	ClientOut        int64 `json:"client_out"`
	CompressionSaved int64 `json:"compression_saved"`
	ImageBytes       int64 `json:"image_bytes"`
	UploadSaved      int64 `json:"upload_saved"`
	ForwardSaved     int64 `json:"forward_saved"`
	Reused           int64 `json:"reused"`
	Misses           int64 `json:"misses"`
}

type RelayTrafficHour struct {
	RelayTrafficKey    `gorm:"embedded"`
	RelayTrafficTotals `gorm:"embedded"`
}

func (RelayTrafficHour) TableName() string { return "relay_traffic_hours" }

func (s *RelayTrafficTotals) add(t RelayTrafficTotals) {
	s.Requests += t.Requests
	s.Failures += t.Failures
	s.WSRequests += t.WSRequests
	s.ClientIn += t.ClientIn
	s.UpstreamOut += t.UpstreamOut
	s.UpstreamIn += t.UpstreamIn
	s.ClientOut += t.ClientOut
	s.ImageBytes += t.ImageBytes
	s.CompressionSaved += t.CompressionSaved
	s.UploadSaved += t.UploadSaved
	s.ForwardSaved += t.ForwardSaved
	s.Reused += t.Reused
	s.Misses += t.Misses
}

var trafficColumns = []string{
	"requests", "failures", "ws_requests", "client_in", "upstream_out", "upstream_in", "client_out",
	"image_bytes", "compression_saved", "upload_saved", "forward_saved", "reused", "misses",
}

// Multiple gateway instances can flush the same hour and session concurrently.
// Only fixed, internal column names are used in these SQL expressions.
func saveTraffic(db *gorm.DB, batch []RelayTrafficHour) error {
	if len(batch) == 0 {
		return nil
	}
	// Gateways flushing overlapping batches acquire row locks in one order.
	sort.Slice(batch, func(i, j int) bool {
		a, b := batch[i], batch[j]
		if a.BucketTs != b.BucketTs {
			return a.BucketTs < b.BucketTs
		}
		if a.UserID != b.UserID {
			return a.UserID < b.UserID
		}
		return a.SessionTag < b.SessionTag
	})
	values := make(map[string]any, len(trafficColumns))
	for _, col := range trafficColumns {
		increment := "excluded." + col
		if db.Dialector.Name() == "mysql" {
			increment = "VALUES(" + col + ")"
		}
		values[col] = gorm.Expr("relay_traffic_hours." + col + " + " + increment)
	}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "bucket_ts"}, {Name: "user_id"}, {Name: "session_tag"}},
		DoUpdates: clause.Assignments(values),
	}).CreateInBatches(&batch, 50).Error
}

const trafficBufferLimit = 8192

// Keep database latency and outages off the relay path. Swap batches under a
// short lock and wait for one final flush after HTTP and WS have drained.
type trafficRecorder struct {
	mu      sync.Mutex
	rows    map[RelayTrafficKey]RelayTrafficTotals
	dropped int64
	db      *gorm.DB
}

var activeTraffic atomic.Pointer[trafficRecorder]

func StartTrafficRecorder() func() {
	r := &trafficRecorder{rows: make(map[RelayTrafficKey]RelayTrafficTotals), db: DB}
	stop, done := make(chan struct{}), make(chan struct{})
	activeTraffic.Store(r)
	go func() {
		defer close(done)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		var nextCleanup time.Time
		for {
			select {
			case now := <-tick.C:
				r.flush()
				if now.After(nextCleanup) {
					nextCleanup = now.Add(time.Hour)
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					if err := r.db.WithContext(ctx).Where("bucket_ts < ?", now.Add(-32*24*time.Hour).Unix()).Delete(&RelayTrafficHour{}).Error; err != nil {
						common.SysError("relay traffic retention cleanup failed")
					}
					cancel()
				}
			case <-stop:
				r.flush()
				return
			}
		}
	}()
	return func() {
		activeTraffic.CompareAndSwap(r, nil)
		close(stop)
		<-done
	}
}

func RecordRelayTraffic(t *common.Traffic, failed bool) {
	r := activeTraffic.Load()
	if r == nil || t == nil || t.UserID <= 0 {
		return
	}
	key := RelayTrafficKey{time.Now().Truncate(time.Hour).Unix(), t.UserID, t.Session}
	row := RelayTrafficTotals{Requests: 1, ClientIn: t.ClientIn.Load(), ClientOut: t.ClientOut.Load(),
		UpstreamIn: t.UpstreamIn.Load(), UpstreamOut: t.UpstreamOut.Load(), ImageBytes: t.Images.Load(), CompressionSaved: t.CompressionSaved.Load(),
		UploadSaved: t.UploadSaved.Load(), ForwardSaved: t.ForwardSaved.Load(), Reused: t.Reused.Load(), Misses: t.Misses.Load()}
	if t.WebSocket {
		row.WSRequests = 1
	}
	if failed && !t.ClientMiss {
		row.Failures = 1
	}
	r.mu.Lock()
	sum, exists := r.rows[key]
	if !exists && len(r.rows) >= trafficBufferLimit {
		r.dropped++
	} else {
		sum.add(row)
		r.rows[key] = sum
	}
	r.mu.Unlock()
}

func (r *trafficRecorder) flush() {
	r.mu.Lock()
	rows, dropped := r.rows, r.dropped
	r.rows, r.dropped = make(map[RelayTrafficKey]RelayTrafficTotals), 0
	r.mu.Unlock()
	if dropped > 0 {
		common.SysError(fmt.Sprintf("relay traffic buffer full, skipped %d samples", dropped))
	}
	if len(rows) == 0 {
		return
	}
	batch := make([]RelayTrafficHour, 0, len(rows))
	for k, v := range rows {
		batch = append(batch, RelayTrafficHour{k, v})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := saveTraffic(r.db.WithContext(ctx), batch); err != nil {
		common.SysError(fmt.Sprintf("relay traffic flush failed for %d aggregates", len(batch)))
	}
}

type RelayTrafficGroup struct {
	UserID             int    `json:"user_id"`
	Username           string `json:"username"`
	SessionTag         string `json:"session_tag"`
	RelayTrafficTotals `gorm:"embedded"`
}
type RelayTrafficPage struct {
	Since   int64               `json:"since"`
	Until   int64               `json:"until"`
	Totals  RelayTrafficTotals  `json:"totals"`
	Items   []RelayTrafficGroup `json:"items"`
	HasMore bool                `json:"has_more"`
}

const TrafficPageSize = 20

type RelayTrafficQuery struct {
	Hours, Page, UserID int
	Group, Username     string
}

func (q RelayTrafficQuery) Valid() bool {
	return (q.Hours == 1 || q.Hours == 24 || q.Hours == 168 || q.Hours == 720) && q.Page >= 1 && q.Page <= 10000 &&
		q.UserID >= 0 && (q.Group == "user" || q.Group == "session") && len(q.Username) <= 128
}

func GetRelayTraffic(ctx context.Context, q RelayTrafficQuery) (*RelayTrafficPage, error) {
	if !q.Valid() {
		return nil, fmt.Errorf("invalid relay traffic query")
	}
	now := time.Now()
	res := &RelayTrafficPage{Since: now.Truncate(time.Hour).Add(-time.Duration(q.Hours-1) * time.Hour).Unix(), Until: now.Unix(), Items: []RelayTrafficGroup{}}
	db := DB.WithContext(ctx)
	query := db.Model(&RelayTrafficHour{}).Where("bucket_ts >= ? AND bucket_ts <= ?", res.Since, res.Until)
	if q.UserID > 0 {
		query = query.Where("user_id = ?", q.UserID)
	}
	if q.Username != "" {
		query = query.Where("user_id IN (?)", db.Model(&User{}).Select("id").Where("username = ?", q.Username))
	}
	sums := make([]string, 0, len(trafficColumns))
	for _, col := range trafficColumns {
		sums = append(sums, "COALESCE(SUM("+col+"),0) AS "+col)
	}
	columns := strings.Join(sums, ", ")
	if err := query.Session(&gorm.Session{}).Select(columns).Scan(&res.Totals).Error; err != nil {
		return nil, err
	}
	if res.Totals.Requests == 0 {
		return res, nil
	}
	group := "user_id"
	if q.Group == "session" {
		group += ", session_tag"
	}
	if err := query.Select(group + ", " + columns).Group(group).
		Order("SUM(client_in + client_out + upstream_in + upstream_out) DESC, " + group).
		Offset((q.Page - 1) * TrafficPageSize).Limit(TrafficPageSize + 1).Scan(&res.Items).Error; err != nil {
		return nil, err
	}
	if len(res.Items) > TrafficPageSize {
		res.HasMore = true
		res.Items = res.Items[:TrafficPageSize]
	}
	ids := make([]int, 0, len(res.Items))
	for _, item := range res.Items {
		ids = append(ids, item.UserID)
	}
	if len(ids) > 0 {
		var users []User
		if err := db.Select("id", "username").Where("id IN ?", ids).Find(&users).Error; err != nil {
			return nil, err
		}
		names := make(map[int]string, len(users))
		for _, u := range users {
			names[u.Id] = u.Username
		}
		for i := range res.Items {
			res.Items[i].Username = names[res.Items[i].UserID]
		}
	}
	return res, nil
}
