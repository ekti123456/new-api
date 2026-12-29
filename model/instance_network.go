package model

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	NetworkBoth       = "both"
	NetworkOutbound   = "outbound"
	NetworkInbound    = "inbound"
	NetworkStaleAfter = 5 * time.Second
)

// NetworkPolicy is scoped to a stable NODE_NAME. CarryBytes is optional
// metered usage before installation and belongs only to the current cycle.
type NetworkPolicy struct {
	LimitBytes   int64  `json:"limit_bytes"`
	CarryBytes   int64  `json:"carry_bytes"`
	AlertPercent int    `json:"alert_percent"`
	ResetDay     int    `json:"reset_day"`
	Direction    string `json:"direction" gorm:"size:12"`
}

func (p NetworkPolicy) Valid() bool {
	const maxBytes = int64(1<<53 - 1)
	return p.LimitBytes >= 0 && p.LimitBytes <= maxBytes && p.CarryBytes >= 0 && p.CarryBytes <= maxBytes &&
		p.AlertPercent >= 1 && p.AlertPercent <= 100 && p.ResetDay >= 1 && p.ResetDay <= 31 &&
		(p.Direction == NetworkBoth || p.Direction == NetworkOutbound || p.Direction == NetworkInbound)
}

type InterfaceBytes struct {
	Name     string `json:"name"`
	Index    int    `json:"index"`
	Received int64  `json:"rx"`
	Sent     int64  `json:"tx"`
}

// InstanceNetwork is one current row per instance, not a time series.
// Keep the raw counters so restarting the service does not charge them again.
type InstanceNetwork struct {
	NodeName      string `json:"node_name" gorm:"type:varchar(128);primaryKey"`
	NetworkPolicy `gorm:"embedded"`
	Interfaces    string `json:"interfaces" gorm:"type:text"`
	DeviceEpoch   string `json:"-" gorm:"size:64"`
	Counters      string `json:"-" gorm:"type:text"`
	OtherEpochs   string `json:"-" gorm:"type:text"`
	SampledAt     int64  `json:"sampled_at_ms"`
	ProcessStart  int64  `json:"-"`
	TotalIn       int64  `json:"total_in"`
	TotalOut      int64  `json:"total_out"`
	InPerSecond   int64  `json:"in_per_second"`
	OutPerSecond  int64  `json:"out_per_second"`
	RateReady     bool   `json:"rate_ready"`
	CycleStart    int64  `json:"cycle_start"`
	CycleIn       int64  `json:"cycle_in"`
	CycleOut      int64  `json:"cycle_out"`
	Notified      int    `json:"-"`
}

func (InstanceNetwork) TableName() string { return "instance_networks" }

type NetworkView struct {
	InstanceNetwork
	UsedBytes  int64 `json:"used_bytes"`
	AlertLevel int   `json:"alert_level"`
	Stale      bool  `json:"stale"`
	NextReset  int64 `json:"next_reset"`
}

func cycleBoundary(now time.Time, day int, monthOffset int) time.Time {
	y, m, _ := now.Date()
	last := time.Date(y, m+time.Month(monthOffset)+1, 0, 0, 0, 0, 0, now.Location())
	return time.Date(last.Year(), last.Month(), min(day, last.Day()), 0, 0, 0, 0, now.Location())
}

func cycleRange(now time.Time, day int) (int64, int64) {
	first := cycleBoundary(now, day, 0)
	if now.Before(first) {
		return cycleBoundary(now, day, -1).Unix(), first.Unix()
	}
	return first.Unix(), cycleBoundary(now, day, 1).Unix()
}

func (n *InstanceNetwork) rollCycle(now time.Time) {
	start, _ := cycleRange(now, n.ResetDay)
	if start != n.CycleStart {
		n.CycleStart = start
		n.CycleIn, n.CycleOut, n.CarryBytes, n.Notified = 0, 0, 0, 0
	}
}

func sumBytes(a, b int64) int64 {
	if b > math.MaxInt64-a {
		return math.MaxInt64
	}
	return a + b
}

func (n InstanceNetwork) used() int64 {
	total := n.CarryBytes
	if n.Direction != NetworkOutbound {
		total = sumBytes(total, n.CycleIn)
	}
	if n.Direction != NetworkInbound {
		total = sumBytes(total, n.CycleOut)
	}
	return total
}

// 0 normal, 1 warning, 2 at or above the allowance.
func (n InstanceNetwork) level() int {
	if n.LimitBytes <= 0 {
		return 0
	}
	used := n.used()
	if used >= n.LimitBytes {
		return 2
	}
	if used*100 >= n.LimitBytes*int64(n.AlertPercent) {
		return 1
	}
	return 0
}

func (n InstanceNetwork) View(now time.Time) NetworkView {
	_, next := cycleRange(now, n.ResetDay)
	stale := n.SampledAt == 0 || now.UnixMilli()-n.SampledAt > NetworkStaleAfter.Milliseconds()
	if stale {
		n.InPerSecond, n.OutPerSecond, n.RateReady = 0, 0, false
	}
	return NetworkView{InstanceNetwork: n, UsedBytes: n.used(), AlertLevel: n.level(), Stale: stale, NextReset: next}
}

type NetworkSample struct {
	Name, Epoch string
	At          time.Time
	StartedAt   int64
	Counters    []InterfaceBytes
}

type networkBaseline struct {
	At      int64  `json:"at"`
	Start   int64  `json:"start"`
	Reading string `json:"reading"`
}

// Keep the current reporter's columns stable while it drains. This also lets
// a previous application version submit deltas during the rolling upgrade.
// All baselines and their common totals share the node row lock.
func (n *InstanceNetwork) apply(sample NetworkSample) error {
	at := sample.At.UnixMilli()
	if n.SampledAt != 0 && sample.At.Unix() < n.CycleStart {
		return nil
	}
	if n.SampledAt == 0 || sample.Epoch == n.DeviceEpoch {
		if n.SampledAt != 0 && (at <= n.SampledAt || sample.StartedAt < n.ProcessStart) {
			return nil
		}
		return n.applyCounters(sample)
	}
	others := make(map[string]networkBaseline)
	if n.OtherEpochs != "" {
		if err := common.UnmarshalJsonStr(n.OtherEpochs, &others); err != nil {
			return err
		}
	}
	prev, known := others[sample.Epoch]
	if at <= prev.At || sample.StartedAt < prev.Start ||
		(!known && (sample.StartedAt < n.ProcessStart || at < n.SampledAt)) {
		return nil
	}
	next := *n
	if known {
		next.DeviceEpoch, next.ProcessStart = sample.Epoch, prev.Start
		next.SampledAt, next.Counters = prev.At, prev.Reading
	}
	if err := next.applyCounters(sample); err != nil {
		return err
	}
	if at-n.SampledAt > NetworkStaleAfter.Milliseconds() && sample.StartedAt >= n.ProcessStart {
		delete(others, sample.Epoch)
		others[n.DeviceEpoch] = networkBaseline{n.SampledAt, n.ProcessStart, n.Counters}
		*n = next
	} else {
		others[sample.Epoch] = networkBaseline{at, sample.StartedAt, next.Counters}
		n.TotalIn, n.TotalOut = next.TotalIn, next.TotalOut
		n.CycleStart, n.CycleIn, n.CycleOut = next.CycleStart, next.CycleIn, next.CycleOut
		n.CarryBytes, n.Notified = next.CarryBytes, next.Notified
	}
	for epoch, reading := range others {
		if at-reading.At > (24*time.Hour).Milliseconds() && reading.Start < n.ProcessStart {
			delete(others, epoch)
		}
	}
	raw, err := common.Marshal(others)
	if err != nil {
		return err
	}
	if len(raw) > 60000 {
		return errors.New("too many overlapping network reporters")
	}
	n.OtherEpochs = string(raw)
	return nil
}

func (n *InstanceNetwork) applyCounters(sample NetworkSample) error {
	if len(sample.Counters) == 0 || sample.At.IsZero() {
		return errors.New("no interface sample")
	}
	var previous []InterfaceBytes
	if n.Counters != "" {
		if err := common.UnmarshalJsonStr(n.Counters, &previous); err != nil {
			return err
		}
	}
	raw, err := common.Marshal(sample.Counters)
	if err != nil {
		return err
	}
	prior := make(map[string]InterfaceBytes, len(previous))
	for _, p := range previous {
		prior[p.Name] = p
	}
	elapsed := sample.At.UnixMilli() - n.SampledAt
	sameBoot := n.DeviceEpoch == sample.Epoch
	n.RateReady = n.SampledAt > 0 && elapsed > 0 && elapsed <= NetworkStaleAfter.Milliseconds() &&
		n.ProcessStart == sample.StartedAt && sameBoot && len(previous) == len(sample.Counters)
	oldCycle := n.CycleStart
	n.rollCycle(sample.At)
	var received, sent int64
	names := make([]string, 0, len(sample.Counters))
	for _, p := range sample.Counters {
		if p.Name == "" || p.Received < 0 || p.Sent < 0 {
			return errors.New("invalid interface counter")
		}
		names = append(names, p.Name)
		before, known := prior[p.Name]
		if n.SampledAt == 0 {
			// Show the OS counters right away, but never assume that earlier
			// traffic belongs to this billing period.
			n.TotalIn = sumBytes(n.TotalIn, p.Received)
			n.TotalOut = sumBytes(n.TotalOut, p.Sent)
			continue
		}
		if sameBoot && (!known || p.Index != before.Index) {
			// A newly selected interface may have been active for months.
			n.RateReady = false
			continue
		}
		in, out := p.Received, p.Sent
		if sameBoot && in >= before.Received {
			in -= before.Received
		} else {
			n.RateReady = false
		}
		if sameBoot && out >= before.Sent {
			out -= before.Sent
		} else {
			n.RateReady = false
		}
		received = sumBytes(received, in)
		sent = sumBytes(sent, out)
	}
	n.TotalIn = sumBytes(n.TotalIn, received)
	n.TotalOut = sumBytes(n.TotalOut, sent)
	// A gap across a billing boundary cannot be attributed to a single month.
	if oldCycle == n.CycleStart || elapsed <= NetworkStaleAfter.Milliseconds() {
		n.CycleIn = sumBytes(n.CycleIn, received)
		n.CycleOut = sumBytes(n.CycleOut, sent)
	}
	n.InPerSecond, n.OutPerSecond = 0, 0
	if n.RateReady {
		n.InPerSecond = int64(math.Round(float64(received) * 1000 / float64(elapsed)))
		n.OutPerSecond = int64(math.Round(float64(sent) * 1000 / float64(elapsed)))
	}
	n.Interfaces = strings.Join(names, ", ")
	n.DeviceEpoch, n.ProcessStart, n.SampledAt = sample.Epoch, sample.StartedAt, sample.At.UnixMilli()
	n.Counters = string(raw)
	return nil
}

func (n *InstanceNetwork) notify(tx *gorm.DB, now time.Time) error {
	level := n.level()
	if level == 0 || level <= n.Notified {
		return nil
	}
	var ids []int
	if err := tx.Model(&User{}).Where("role = ? AND status = ?", common.RoleRootUser, common.UserStatusEnabled).Pluck("id", &ids).Error; err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	direction := map[string]string{NetworkBoth: "双向", NetworkInbound: "下行", NetworkOutbound: "上行"}[n.Direction]
	threshold := n.AlertPercent
	if level == 2 {
		threshold = 100
	}
	for _, id := range ids {
		message := &UserNotification{UserId: id, Title: "实例流量提醒", CreatedAt: now.Unix(),
			Content: fmt.Sprintf("实例 %s 本期%s流量已达到额度的 %d%%，已用 %.3f GB，额度 %.3f GB。", n.NodeName, direction, threshold, float64(n.used())/1e9, float64(n.LimitBytes)/1e9)}
		if err := createUserNotificationTx(tx, message); err != nil {
			return err
		}
	}
	n.Notified = level
	return nil
}

// Network readings and threshold notifications commit together. Settings
// writes use the same row lock, so a sampler cannot overwrite a new limit.
func RecordInstanceNetwork(ctx context.Context, sample NetworkSample) error {
	if sample.Name == "" || len(sample.Name) > 128 {
		return errors.New("invalid instance name")
	}
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n InstanceNetwork
		err := lockForUpdate(tx).Where("node_name = ?", sample.Name).Take(&n).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			n = InstanceNetwork{NodeName: sample.Name, NetworkPolicy: NetworkPolicy{AlertPercent: 80, ResetDay: 1, Direction: NetworkBoth}}
			if err = n.apply(sample); err != nil {
				return err
			}
			return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&n).Error
		}
		if err != nil {
			return err
		}
		if err = n.apply(sample); err != nil {
			return err
		}
		if err = n.notify(tx, sample.At); err != nil {
			return err
		}
		return tx.Model(&n).Select("*").Omit("node_name").Updates(&n).Error
	})
}

func SetInstanceNetworkPolicy(ctx context.Context, name string, p NetworkPolicy, now time.Time) (NetworkView, error) {
	var n InstanceNetwork
	if name == "" || len(name) > 128 || !p.Valid() {
		return NetworkView{}, errors.New("invalid network policy")
	}
	err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockForUpdate(tx).Where("node_name = ?", name).Take(&n).Error; err != nil {
			return err
		}
		n.rollCycle(now)
		if n.NetworkPolicy != p {
			if n.ResetDay != p.ResetDay {
				n.CycleStart, _ = cycleRange(now, p.ResetDay)
				n.CycleIn, n.CycleOut = 0, 0
			}
			n.NetworkPolicy = p
			n.Notified = 0
		}
		if err := n.notify(tx, now); err != nil {
			return err
		}
		return tx.Model(&n).Select("*").Omit("node_name").Updates(&n).Error
	})
	return n.View(now), err
}

func InstanceNetworks(ctx context.Context, now time.Time) ([]NetworkView, error) {
	db := DB.WithContext(ctx)
	var all []InstanceNetwork
	if err := db.Where("node_name IN (?)", db.Model(&SystemInstance{}).Select("node_name")).Order("node_name ASC").Find(&all).Error; err != nil {
		return nil, err
	}
	out := make([]NetworkView, 0, len(all))
	for _, n := range all {
		out = append(out, n.View(now))
	}
	return out, nil
}
