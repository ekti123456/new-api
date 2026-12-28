package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	netstats "github.com/shirou/gopsutil/net"
)

// Select the active default egress interface instead of summing bridges,
// veth devices and loopback along with the physical NIC.
func defaultEgressDevices(ipv4, ipv6 []byte) map[string]bool {
	names := map[string]bool{}
	best := int64(math.MaxInt64)
	for _, line := range strings.Split(string(ipv4), "\n") {
		f := strings.Fields(line)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		flags, e := strconv.ParseUint(f[3], 16, 32)
		metric, e2 := strconv.ParseInt(f[6], 10, 64)
		if e != nil || e2 != nil || flags&1 == 0 || metric > best {
			continue
		}
		if metric < best {
			best = metric
			clear(names)
		}
		names[f[0]] = true
	}
	best = math.MaxInt64
	v6 := make(map[string]bool)
	for _, line := range strings.Split(string(ipv6), "\n") {
		f := strings.Fields(line)
		if len(f) < 10 || f[0] != strings.Repeat("0", 32) || f[1] != "00" || f[9] == "lo" {
			continue
		}
		flags, e := strconv.ParseUint(f[8], 16, 32)
		metric, e2 := strconv.ParseInt(f[5], 16, 64)
		if e != nil || e2 != nil || flags&1 == 0 || flags&0x200 != 0 || metric > best {
			continue
		}
		if metric < best {
			best = metric
			clear(v6)
		}
		v6[f[9]] = true
	}
	for name := range v6 {
		names[name] = true
	}
	return names
}

func selectedNICs(all []net.Interface, defaults map[string]bool, configured string) map[string]int {
	selected := map[string]int{}
	explicit := strings.TrimSpace(configured) != ""
	if explicit {
		defaults = map[string]bool{}
		for _, v := range strings.Split(configured, ",") {
			if n := strings.TrimSpace(v); n != "" {
				defaults[n] = true
			}
		}
	}
	for _, nic := range all {
		if nic.Flags&net.FlagUp == 0 || nic.Flags&net.FlagLoopback != 0 {
			continue
		}
		if explicit || len(defaults) > 0 {
			if !defaults[nic.Name] {
				continue
			}
		} else {
			name := strings.ToLower(nic.Name)
			if strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") ||
				strings.HasPrefix(name, "bridge") || strings.HasPrefix(name, "awdl") || strings.HasPrefix(name, "llw") ||
				strings.HasPrefix(name, "utun") || strings.HasPrefix(name, "virbr") || strings.HasPrefix(name, "tun") {
				continue
			}
		}
		selected[nic.Name] = nic.Index
	}
	return selected
}

func networkCounters(ctx context.Context, configured string) ([]model.InterfaceBytes, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	v4, _ := os.ReadFile("/proc/net/route")
	v6, _ := os.ReadFile("/proc/net/ipv6_route")
	devices := selectedNICs(all, defaultEgressDevices(v4, v6), configured)
	if len(devices) == 0 {
		return nil, errors.New("no active traffic interface")
	}
	counters, err := netstats.IOCountersWithContext(ctx, true)
	if err != nil {
		return nil, err
	}
	var out []model.InterfaceBytes
	for _, nic := range counters {
		index, ok := devices[nic.Name]
		if !ok || nic.BytesRecv > math.MaxInt64 || nic.BytesSent > math.MaxInt64 {
			continue
		}
		out = append(out, model.InterfaceBytes{Name: nic.Name, Index: index, Received: int64(nic.BytesRecv), Sent: int64(nic.BytesSent)})
		delete(devices, nic.Name)
	}
	if len(out) == 0 {
		return nil, errors.New("network counters unavailable")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// System info heartbeats retain their normal interval. The much smaller
// network sample is shared by all viewers and collected even with the UI closed.
func StartNetworkReporter() func() {
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	name := common.GetNodeIdentity().Name
	if strings.TrimSpace(name) == "" {
		name, _ = os.Hostname()
	}
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	ns, _ := os.Readlink("/proc/self/ns/net")
	digest := sha256.Sum256(append(boot, ns...))
	epoch := hex.EncodeToString(digest[:])
	configured := os.Getenv("INSTANCE_TRAFFIC_INTERFACES")
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var lastError time.Time
		for {
			readCtx, cancel := context.WithTimeout(ctx, 950*time.Millisecond)
			nics, err := networkCounters(readCtx, configured)
			if err == nil {
				err = model.RecordInstanceNetwork(readCtx, model.NetworkSample{Name: name, At: time.Now(), StartedAt: common.StartTime, Epoch: epoch, Counters: nics})
			}
			cancel()
			if err != nil && ctx.Err() == nil && time.Since(lastError) > time.Minute {
				lastError = time.Now()
				common.SysError("instance traffic sample failed: " + err.Error())
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { stop(); <-done }
}
