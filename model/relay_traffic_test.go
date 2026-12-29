package model

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupTrafficDB(t *testing.T) *gorm.DB {
	t.Helper()
	old := DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	d, err := db.DB()
	require.NoError(t, err)
	d.SetMaxOpenConns(1)
	DB = db
	t.Cleanup(func() { DB = old; require.NoError(t, d.Close()) })
	require.NoError(t, db.AutoMigrate(&User{}, &RelayTrafficHour{}, &RelayURLHour{}))
	require.NoError(t, db.Create(&User{Id: 10, Username: "ten", AffCode: "10"}).Error)
	require.NoError(t, db.Create(&User{Id: 20, Username: "twenty", AffCode: "20"}).Error)
	return db
}

func TestRelayTrafficSessionBoundariesAndFlush(t *testing.T) {
	db := setupTrafficDB(t)
	stop := StartTrafficRecorder()
	var wg sync.WaitGroup
	meter := func(u, token int, session string, ws, failed bool) {
		tm := &common.Traffic{WebSocket: ws}
		tm.SetSession(u, token, session)
		tm.ClientIn.Store(101)
		tm.UpstreamOut.Store(51)
		tm.UpstreamIn.Store(15)
		tm.ClientOut.Store(20)
		tm.Images.Store(100)
		tm.RepeatedImages.Store(17)
		tm.ForwardSaved.Store(30)
		tm.CompressionSaved.Store(20)
		tm.UploadSaved.Store(2)
		tm.Reused.Store(1)
		RecordRelayTraffic(tm, failed)
	}
	for i := 0; i < 100; i++ {
		wg.Go(func() { meter(10, 1, "original-session", false, false) })
	}
	wg.Wait()
	activeTraffic.Load().flush()
	meter(10, 1, "original-session", true, false)
	meter(10, 2, "original-session", false, true)
	meter(20, 1, "original-session", false, false)
	meter(20, 1, "", false, true)
	meter(0, 1, "anonymous", false, false)
	stop()
	q, err := GetRelayTraffic(t.Context(), RelayTrafficQuery{Hours: 24, Page: 1, UserID: 0, Group: "user"})
	require.NoError(t, err)
	require.Len(t, q.Items, 2)
	require.Equal(t, "ten", q.Items[0].Username)
	require.Equal(t, int64(102), q.Items[0].Requests)
	require.Equal(t, int64(104), q.Totals.Requests)
	require.Equal(t, int64(104*101), q.Totals.ClientIn)
	require.Equal(t, int64(104*51), q.Totals.UpstreamOut)
	require.Equal(t, int64(104*15), q.Totals.UpstreamIn)
	require.Equal(t, int64(104*20), q.Totals.ClientOut)
	require.Equal(t, int64(104*100), q.Totals.ImageBytes)
	require.Equal(t, int64(104*17), q.Totals.RepeatedImageBytes)
	require.Equal(t, int64(104*30), q.Totals.ForwardSaved)
	require.Equal(t, int64(104*20), q.Totals.CompressionSaved)
	require.Equal(t, int64(104*2), q.Totals.UploadSaved)
	require.Equal(t, int64(104), q.Totals.Reused)
	require.Equal(t, int64(1), q.Totals.WSRequests)
	require.Equal(t, int64(2), q.Totals.Failures)
	q, err = GetRelayTraffic(t.Context(), RelayTrafficQuery{Hours: 24, Page: 1, UserID: 10, Group: "session"})
	require.NoError(t, err)
	require.Len(t, q.Items, 2)
	require.Equal(t, int64(101), q.Items[0].Requests)
	require.Equal(t, int64(101*17), q.Items[0].RepeatedImageBytes)
	require.Len(t, q.Items[0].SessionTag, 24)
	require.NotEqual(t, q.Items[0].SessionTag, q.Items[1].SessionTag)
	require.Equal(t, int64(102), q.Totals.Requests)
	q, err = GetRelayTraffic(t.Context(), RelayTrafficQuery{Hours: 24, Page: 1, UserID: 0, Group: "session"})
	require.NoError(t, err)
	require.Len(t, q.Items, 4)
	var all []RelayTrafficHour
	require.NoError(t, db.Find(&all).Error)
	data, err := common.Marshal(all)
	require.NoError(t, err)
	require.NotContains(t, string(data), "original-session")
	require.NotContains(t, string(data), "anonymous")
}

func TestRelayTrafficWindowsUpsertAndPages(t *testing.T) {
	db := setupTrafficDB(t)
	now := time.Now().Truncate(time.Hour).Unix()
	var rows []RelayTrafficHour
	for i := 1; i <= 25; i++ {
		rows = append(rows, RelayTrafficHour{RelayTrafficKey{now, 10, fmt.Sprintf("%024d", i)}, RelayTrafficTotals{Requests: 1, ClientIn: int64(i), Misses: 1}})
	}
	require.NoError(t, saveTraffic(db, rows))
	require.NoError(t, saveTraffic(db, rows))
	require.NoError(t, saveTraffic(db, []RelayTrafficHour{
		{RelayTrafficKey{now - 25*3600, 20, ""}, RelayTrafficTotals{Requests: 1, ClientOut: 70}},
		{RelayTrafficKey{now - 800*3600, 20, ""}, RelayTrafficTotals{Requests: 1, ClientOut: 300}},
	}))
	a, err := GetRelayTraffic(t.Context(), RelayTrafficQuery{Hours: 24, Page: 1, UserID: 0, Group: "session"})
	require.NoError(t, err)
	require.Len(t, a.Items, TrafficPageSize)
	require.True(t, a.HasMore)
	require.Equal(t, int64(50), a.Totals.Requests)
	require.Equal(t, int64(650), a.Totals.ClientIn)
	require.Equal(t, int64(50), a.Totals.Misses)
	b, err := GetRelayTraffic(t.Context(), RelayTrafficQuery{Hours: 24, Page: 2, UserID: 0, Group: "session"})
	require.NoError(t, err)
	require.Len(t, b.Items, 5)
	require.False(t, b.HasMore)
	require.Equal(t, int64(2), b.Items[4].ClientIn)
	q, err := GetRelayTraffic(t.Context(), RelayTrafficQuery{Hours: 168, Page: 1, UserID: 20, Group: "user"})
	require.NoError(t, err)
	require.Equal(t, int64(70), q.Totals.ClientOut)
	q, err = GetRelayTraffic(t.Context(), RelayTrafficQuery{Hours: 24, Page: 1, UserID: 20, Group: "user"})
	require.NoError(t, err)
	require.Empty(t, q.Items)
	require.Zero(t, q.Totals)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = GetRelayTraffic(ctx, RelayTrafficQuery{Hours: 24, Page: 1, UserID: 0, Group: "user"})
	require.ErrorIs(t, err, context.Canceled)
	for _, bad := range [][3]int{{0, 1, 0}, {24, 0, 1}, {24, 1, -1}, {24, 10001, 1}} {
		_, err = GetRelayTraffic(t.Context(), RelayTrafficQuery{Hours: bad[0], Page: bad[1], UserID: bad[2], Group: "user"})
		require.Error(t, err)
	}
}

func TestRelayTrafficURLAndEndpointDrillDown(t *testing.T) {
	setupTrafficDB(t)
	stop := StartTrafficRecorder()
	add := func(id int, host, route string, upload int64) {
		tr := &common.Traffic{UserID: id, AccessURL: host, Route: route}
		tr.ClientIn.Store(upload)
		tr.UpstreamOut.Store(upload + 25)
		RecordRelayTraffic(tr, false)
	}
	add(10, "https://a.example", "POST /v1/files", 500)
	add(10, "https://b.example", "POST /v1/responses", 300)
	add(20, "https://a.example", "WS /v1/responses", 100)
	activeTraffic.Load().flush()
	add(10, "https://a.example", "POST /v1/files", 500)
	stop()
	q := RelayTrafficQuery{Group: "url", Page: 1, Hours: 24}
	page, err := GetRelayTraffic(t.Context(), q)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.Equal(t, "https://a.example", page.Items[0].AccessURL)
	require.Equal(t, int64(1100), page.Items[0].ClientIn)
	require.Equal(t, int64(4), page.Totals.Requests)
	q.Group = "route"
	q.AccessURL = "https://a.example"
	page, err = GetRelayTraffic(t.Context(), q)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.Equal(t, "POST /v1/files", page.Items[0].Route)
	require.Equal(t, int64(1000), page.Items[0].ClientIn)
	q.Username = "twenty"
	page, err = GetRelayTraffic(t.Context(), q)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "WS /v1/responses", page.Items[0].Route)
	q.UserID = 10
	page, err = GetRelayTraffic(t.Context(), q)
	require.NoError(t, err)
	require.Empty(t, page.Items)
	q = RelayTrafficQuery{Group: "user", Page: 1, Hours: 24}
	page, err = GetRelayTraffic(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, int64(4), page.Totals.Requests)
	require.Equal(t, int64(1400), page.Totals.ClientIn)
}

func TestRelayTrafficOneQueryPerFilterPerSecond(t *testing.T) {
	var c relayPageCache
	q := RelayTrafficQuery{Group: "url", Hours: 24, Page: 1}
	var calls atomic.Int64
	load := func(_ context.Context, q RelayTrafficQuery) (*RelayTrafficPage, error) {
		calls.Add(1)
		return &RelayTrafficPage{Since: int64(q.UserID)}, nil
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			res, err := c.read(t.Context(), q, 10, load)
			assert.NoError(t, err)
			assert.Equal(t, int64(0), res.Since)
		})
	}
	wg.Wait()
	require.Equal(t, int64(1), calls.Load())
	q.UserID = 70
	next, err := c.read(t.Context(), q, 10, load)
	require.NoError(t, err)
	require.Equal(t, int64(70), next.Since)
	_, err = c.read(t.Context(), q, 11, load)
	require.NoError(t, err)
	require.Equal(t, int64(3), calls.Load())
	_, err = c.read(t.Context(), q, 12, func(context.Context, RelayTrafficQuery) (*RelayTrafficPage, error) {
		return nil, context.DeadlineExceeded
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, err = c.read(t.Context(), q, 12, load)
	require.NoError(t, err)
	require.Equal(t, int64(4), calls.Load())
}
