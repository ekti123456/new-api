package model

import (
	"context"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupNetworkDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupTrafficDB(t)
	require.NoError(t, db.AutoMigrate(&SystemInstance{}, &InstanceNetwork{}, &UserNotification{}))
	require.NoError(t, db.Model(&User{}).Where("id = ?", 10).Updates(map[string]any{"role": common.RoleRootUser, "status": common.UserStatusEnabled}).Error)
	return db
}

func TestInstanceNetworkCountersAndReminders(t *testing.T) {
	db := setupNetworkDB(t)
	now := time.Date(2026, time.December, 25, 8, 10, 0, 0, time.UTC)
	require.NoError(t, UpsertSystemInstance("gateway", nil, now.Unix(), now.Unix()))
	read := func() NetworkView {
		rows, err := InstanceNetworks(t.Context(), now)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		return rows[0]
	}
	advance := func(in, out, started int64) {
		err := RecordInstanceNetwork(t.Context(), NetworkSample{Name: "gateway", Epoch: "boot1", StartedAt: started, At: now,
			Counters: []InterfaceBytes{{Name: "eth0", Index: 2, Received: in, Sent: out}}})
		require.NoError(t, err)
	}
	advance(4_000_000_000, 5_000_000_000, 100)
	row := read()
	assert.Equal(t, int64(4_000_000_000), row.TotalIn)
	assert.Equal(t, int64(5_000_000_000), row.TotalOut)
	assert.False(t, row.RateReady)
	assert.Zero(t, row.UsedBytes)
	cfg := NetworkPolicy{Direction: NetworkBoth, LimitBytes: 1000, AlertPercent: 80, ResetDay: 1, CarryBytes: 100}
	view, err := SetInstanceNetworkPolicy(t.Context(), "gateway", cfg, now)
	require.NoError(t, err)
	assert.Equal(t, int64(100), view.UsedBytes)
	now = now.Add(2 * time.Second)
	advance(4_000_000_500, 5_000_000_200, 100)
	row = read()
	require.True(t, row.RateReady)
	require.Equal(t, int64(250), row.InPerSecond)
	require.Equal(t, int64(100), row.OutPerSecond)
	require.Equal(t, int64(800), row.UsedBytes)
	require.Equal(t, 1, row.AlertLevel)
	now = now.Add(time.Second)
	advance(4_000_000_510, 5_000_000_210, 100)
	_, err = SetInstanceNetworkPolicy(t.Context(), "gateway", cfg, now)
	require.NoError(t, err)
	var notices []UserNotification
	require.NoError(t, db.Find(&notices).Error)
	require.Len(t, notices, 1)
	assert.Equal(t, 10, notices[0].UserId)
	assert.Contains(t, notices[0].Content, "80%")
	now = now.Add(5 * time.Minute)
	advance(4_000_000_600, 5_000_000_300, 200)
	row = read()
	require.False(t, row.RateReady)
	require.Equal(t, int64(1000), row.UsedBytes)
	require.Equal(t, 2, row.AlertLevel)
	now = now.Add(time.Second)
	advance(50, 60, 200)
	row = read()
	require.False(t, row.RateReady)
	require.Equal(t, int64(4_000_000_650), row.TotalIn)
	require.Equal(t, int64(1110), row.UsedBytes)
	require.NoError(t, db.Order("id").Find(&notices).Error)
	require.Len(t, notices, 2)
	require.Contains(t, notices[1].Content, "100%")
	now = now.Add(15 * time.Second)
	require.True(t, read().Stale)
	now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	advance(100, 120, 200)
	row = read()
	require.Zero(t, row.UsedBytes)
	require.Zero(t, row.CarryBytes)
	require.Zero(t, row.AlertLevel)
	require.Equal(t, int64(4_000_000_700), row.TotalIn)
	now = now.Add(time.Second)
	advance(700, 320, 200)
	require.NoError(t, db.Find(&notices).Error)
	require.Len(t, notices, 3)
	require.Equal(t, 1, read().AlertLevel)
}

func TestNetworkScopeAndCounterEpoch(t *testing.T) {
	n := InstanceNetwork{NetworkPolicy: NetworkPolicy{Direction: NetworkOutbound, ResetDay: 31, AlertPercent: 75}}
	now := time.Date(2028, 2, 28, 8, 0, 0, 0, time.UTC)
	first, next := cycleRange(now, 31)
	require.Equal(t, "2028-01-31", time.Unix(first, 0).UTC().Format(time.DateOnly))
	require.Equal(t, "2028-02-29", time.Unix(next, 0).UTC().Format(time.DateOnly))
	s := NetworkSample{At: now, Name: "n", Epoch: "a", Counters: []InterfaceBytes{{Name: "eth0", Index: 1, Received: 100, Sent: 200}}}
	require.NoError(t, n.apply(s))
	s.At = s.At.Add(time.Second)
	s.Counters = []InterfaceBytes{{Name: "eth0", Index: 1, Received: 200, Sent: 250}, {Name: "eth1", Index: 2, Received: 9_000_000, Sent: 10_000_000}}
	require.NoError(t, n.apply(s))
	require.Equal(t, int64(50), n.used())
	n.Direction = NetworkInbound
	require.Equal(t, int64(100), n.used())
	s.At = s.At.Add(time.Second)
	s.Epoch = "b"
	s.Counters = []InterfaceBytes{{Name: "eth0", Index: 1, Received: 240, Sent: 530}}
	require.NoError(t, n.apply(s))
	require.Equal(t, int64(340), n.used())
	require.False(t, n.RateReady)
	n.Direction = NetworkBoth
	require.Equal(t, int64(920), n.used())
	n.LimitBytes = 0
	require.Zero(t, n.level())
}

func TestNetworkNotificationAtomicity(t *testing.T) {
	db := setupNetworkDB(t)
	ctx := context.Background()
	now := time.Now()
	s := NetworkSample{Name: "n", Epoch: "A", At: now, Counters: []InterfaceBytes{{Name: "e", Index: 1}}}
	require.NoError(t, RecordInstanceNetwork(ctx, s))
	p := NetworkPolicy{ResetDay: 1, LimitBytes: 10, AlertPercent: 50, Direction: NetworkOutbound}
	_, err := SetInstanceNetworkPolicy(ctx, "n", p, now)
	require.NoError(t, err)
	require.NoError(t, db.Migrator().DropTable(&UserNotification{}))
	s.At = s.At.Add(time.Second)
	s.Counters[0].Sent = 8
	require.Error(t, RecordInstanceNetwork(ctx, s))
	require.NoError(t, db.AutoMigrate(&UserNotification{}))
	require.NoError(t, RecordInstanceNetwork(ctx, s))
	require.NoError(t, RecordInstanceNetwork(ctx, s))
	var ns []UserNotification
	require.NoError(t, db.Find(&ns).Error)
	require.Len(t, ns, 1)
	p.ResetDay = 0
	_, err = SetInstanceNetworkPolicy(ctx, "n", p, now)
	require.Error(t, err)
}
