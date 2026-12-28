package model

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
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
	require.NoError(t, db.AutoMigrate(&User{}, &RelayTrafficHour{}))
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
