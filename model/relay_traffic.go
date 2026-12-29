package model

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	RepeatedImageBytes int64 `json:"repeated_image_bytes" gorm:"not null;default:0"`
	Requests           int64 `json:"requests"`
	Failures           int64 `json:"failures"`
	WSRequests         int64 `json:"ws_requests"`
	ClientIn           int64 `json:"client_in"`
	UpstreamOut        int64 `json:"upstream_out"`
	UpstreamIn         int64 `json:"upstream_in"`
	ClientOut          int64 `json:"client_out"`
	CompressionSaved   int64 `json:"compression_saved"`
	ImageBytes         int64 `json:"image_bytes"`
	UploadSaved        int64 `json:"upload_saved"`
	ForwardSaved       int64 `json:"forward_saved"`
	Reused             int64 `json:"reused"`
	Misses             int64 `json:"misses"`
}

type RelayTrafficHour struct {
	RelayTrafficKey    `gorm:"embedded"`
	RelayTrafficTotals `gorm:"embedded"`
}

func (RelayTrafficHour) TableName() string { return "relay_traffic_hours" }

// A separate rollup leaves existing session primary keys and historical
// counters intact. Routes never contain a raw query or a concrete file ID.
type RelayURLKey struct {
	BucketTs  int64  `gorm:"primaryKey;autoIncrement:false;index:idx_traffic_url_user,priority:2"`
	UserID    int    `gorm:"primaryKey;autoIncrement:false;index:idx_traffic_url_user,priority:1"`
	Route     string `gorm:"size:160"`
	AccessURL string `gorm:"size:272"`
}

type RelayURLHour struct {
	// A fixed-length key keeps the composite index within MySQL limits.
	RouteKey           string `gorm:"primaryKey;size:64"`
	RelayURLKey        `gorm:"embedded"`
	RelayTrafficTotals `gorm:"embedded"`
}

func (RelayURLHour) TableName() string { return "relay_url_hours" }

func (s *RelayTrafficTotals) add(t RelayTrafficTotals) {
	s.Requests += t.Requests
	s.Failures += t.Failures
	s.WSRequests += t.WSRequests
	s.ClientIn += t.ClientIn
	s.UpstreamOut += t.UpstreamOut
	s.UpstreamIn += t.UpstreamIn
	s.ClientOut += t.ClientOut
	s.ImageBytes += t.ImageBytes
	s.RepeatedImageBytes += t.RepeatedImageBytes
	s.CompressionSaved += t.CompressionSaved
	s.UploadSaved += t.UploadSaved
	s.ForwardSaved += t.ForwardSaved
	s.Reused += t.Reused
	s.Misses += t.Misses
}

var trafficColumns = []string{
	"requests", "failures", "ws_requests", "client_in", "upstream_out", "upstream_in", "client_out",
	"image_bytes", "repeated_image_bytes", "compression_saved", "upload_saved", "forward_saved", "reused", "misses",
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
	return upsertTraffic(db, RelayTrafficHour{}.TableName(), "session_tag", &batch)
}

func saveURLTraffic(db *gorm.DB, rows map[RelayURLKey]RelayTrafficTotals) error {
	if len(rows) == 0 {
		return nil
	}
	batch := make([]RelayURLHour, 0, len(rows))
	for k, v := range rows {
		digest := sha256.Sum256([]byte(k.AccessURL + "\x00" + k.Route))
		batch = append(batch, RelayURLHour{RouteKey: hex.EncodeToString(digest[:]), RelayURLKey: k, RelayTrafficTotals: v})
	}
	sort.Slice(batch, func(i, j int) bool {
		a, b := batch[i], batch[j]
		if a.BucketTs != b.BucketTs {
			return a.BucketTs < b.BucketTs
		}
		if a.UserID != b.UserID {
			return a.UserID < b.UserID
		}
		return a.RouteKey < b.RouteKey
	})
	return upsertTraffic(db, RelayURLHour{}.TableName(), "route_key", &batch)
}

func upsertTraffic(db *gorm.DB, table, dimension string, rows any) error {
	values := make(map[string]any, len(trafficColumns))
	for _, col := range trafficColumns {
		increment := "excluded." + col
		if db.Dialector.Name() == "mysql" {
			increment = "VALUES(" + col + ")"
		}
		values[col] = gorm.Expr(table + "." + col + " + " + increment)
	}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "bucket_ts"}, {Name: "user_id"}, {Name: dimension}},
		DoUpdates: clause.Assignments(values),
	}).CreateInBatches(rows, 50).Error
}

const trafficBufferLimit = 8192

// Keep database latency and outages off the relay path. Swap batches under a
// short lock and wait for one final flush after HTTP and WS have drained.
type trafficRecorder struct {
	mu      sync.Mutex
	rows    map[RelayTrafficKey]RelayTrafficTotals
	routes  map[RelayURLKey]RelayTrafficTotals
	dropped int64
	db      *gorm.DB
	pages   relayPageCache
}

var activeTraffic atomic.Pointer[trafficRecorder]

func StartTrafficRecorder() func() {
	r := &trafficRecorder{rows: make(map[RelayTrafficKey]RelayTrafficTotals), routes: make(map[RelayURLKey]RelayTrafficTotals), db: DB}
	stop, done := make(chan struct{}), make(chan struct{})
	activeTraffic.Store(r)
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Second)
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
					if err := r.db.WithContext(ctx).Where("bucket_ts < ?", now.Add(-32*24*time.Hour).Unix()).Delete(&RelayURLHour{}).Error; err != nil {
						common.SysError("relay URL retention cleanup failed")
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
		UpstreamIn: t.UpstreamIn.Load(), UpstreamOut: t.UpstreamOut.Load(), ImageBytes: t.Images.Load(), RepeatedImageBytes: t.RepeatedImages.Load(), CompressionSaved: t.CompressionSaved.Load(),
		UploadSaved: t.UploadSaved.Load(), ForwardSaved: t.ForwardSaved.Load(), Reused: t.Reused.Load(), Misses: t.Misses.Load()}
	if t.WebSocket {
		row.WSRequests = 1
	}
	if failed && !t.ClientMiss {
		row.Failures = 1
	}
	r.mu.Lock()
	sum, exists := r.rows[key]
	route := RelayURLKey{BucketTs: key.BucketTs, UserID: key.UserID, Route: t.Route, AccessURL: t.AccessURL}
	urlSum, known := r.routes[route]
	if (!exists && len(r.rows) >= trafficBufferLimit) || (!known && len(r.routes) >= trafficBufferLimit) {
		r.dropped++
	} else {
		sum.add(row)
		r.rows[key] = sum
		if route.Route != "" {
			urlSum.add(row)
			r.routes[route] = urlSum
		}
	}
	r.mu.Unlock()
}

func (r *trafficRecorder) flush() {
	r.mu.Lock()
	rows, dropped := r.rows, r.dropped
	routes := r.routes
	r.routes = make(map[RelayURLKey]RelayTrafficTotals)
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
	if err := saveURLTraffic(r.db.WithContext(ctx), routes); err != nil {
		common.SysError(fmt.Sprintf("relay URL traffic flush failed for %d aggregates", len(routes)))
	}
}

type RelayTrafficGroup struct {
	AccessURL          string `json:"access_url,omitempty"`
	Route              string `json:"route,omitempty"`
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
	Hours, Page, UserID        int
	Group, Username, AccessURL string
}

func (q RelayTrafficQuery) Valid() bool {
	return (q.Hours == 1 || q.Hours == 24 || q.Hours == 168 || q.Hours == 720) && q.Page >= 1 && q.Page <= 10000 &&
		q.UserID >= 0 && (q.Group == "user" || q.Group == "session" || q.Group == "url" || q.Group == "route") && len(q.Username) <= 128 &&
		(q.AccessURL == "" || q.Group == "route" && len(q.AccessURL) <= 272)
}

func GetRelayTraffic(ctx context.Context, q RelayTrafficQuery) (*RelayTrafficPage, error) {
	if !q.Valid() {
		return nil, fmt.Errorf("invalid relay traffic query")
	}
	if recorder := activeTraffic.Load(); recorder != nil && recorder.db == DB {
		return recorder.pages.read(ctx, q, time.Now().Unix(), queryRelayTraffic)
	}
	return queryRelayTraffic(ctx, q)
}

// All viewers of the same filter share a single aggregate query per second.
// Bound memory and never hold the recording lock while waiting for SQL.
type relayPageCache struct {
	mu     sync.Mutex
	second int64
	pages  map[RelayTrafficQuery]*relayPageResult
}

type relayPageResult struct {
	ready chan struct{}
	data  *RelayTrafficPage
	err   error
}

func (c *relayPageCache) read(ctx context.Context, q RelayTrafficQuery, second int64, load func(context.Context, RelayTrafficQuery) (*RelayTrafficPage, error)) (*RelayTrafficPage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.second != second || c.pages == nil {
		c.second = second
		c.pages = make(map[RelayTrafficQuery]*relayPageResult)
	}
	if existing := c.pages[q]; existing != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-existing.ready:
			return existing.data, existing.err
		}
	}
	if len(c.pages) >= 128 {
		c.mu.Unlock()
		return load(ctx, q)
	}
	entry := &relayPageResult{ready: make(chan struct{})}
	c.pages[q] = entry
	c.mu.Unlock()
	entry.data, entry.err = load(ctx, q)
	c.mu.Lock()
	if entry.err != nil && c.pages[q] == entry {
		delete(c.pages, q)
	}
	close(entry.ready)
	c.mu.Unlock()
	return entry.data, entry.err
}

func queryRelayTraffic(ctx context.Context, q RelayTrafficQuery) (*RelayTrafficPage, error) {
	now := time.Now()
	res := &RelayTrafficPage{Since: now.Truncate(time.Hour).Add(-time.Duration(q.Hours-1) * time.Hour).Unix(), Until: now.Unix(), Items: []RelayTrafficGroup{}}
	db := DB.WithContext(ctx)
	var table any = &RelayTrafficHour{}
	if q.Group == "url" || q.Group == "route" {
		table = &RelayURLHour{}
	}
	query := db.Model(table).Where("bucket_ts >= ? AND bucket_ts <= ?", res.Since, res.Until)
	if q.UserID > 0 {
		query = query.Where("user_id = ?", q.UserID)
	}
	if q.AccessURL != "" {
		query = query.Where("access_url = ?", q.AccessURL)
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
	} else if q.Group == "url" {
		group = "access_url"
	} else if q.Group == "route" {
		group = "route"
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
	if q.Group == "url" || q.Group == "route" {
		return res, nil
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
