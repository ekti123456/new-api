package service

import (
	"net"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNetworkSelectionAvoidsBridgeDoubleCounting(t *testing.T) {
	devices := []net.Interface{{Name: "lo", Index: 1, Flags: net.FlagLoopback | net.FlagUp}, {Name: "eth0", Index: 2, Flags: net.FlagUp}, {Name: "docker0", Index: 3, Flags: net.FlagUp}, {Name: "veth123", Index: 4, Flags: net.FlagUp}, {Name: "ens5", Index: 5, Flags: net.FlagUp}, {Name: "eth9", Index: 9}}
	route := defaultEgressDevices([]byte("Iface Destination Gateway Flags RefCnt Use Metric Mask\nens5 00000000 ABCD 0003 0 0 100 00000000\neth0 00000000 ABCD 0003 0 0 1 00000000\n"), nil)
	require.Equal(t, map[string]int{"eth0": 2}, selectedNICs(devices, route, ""))
	require.Equal(t, map[string]int{"eth0": 2, "ens5": 5}, selectedNICs(devices, nil, ""))
	require.Equal(t, map[string]int{"ens5": 5}, selectedNICs(devices, route, " ens5,lo,eth9"))
	require.Empty(t, selectedNICs(devices, nil, "missing"))
	v6 := defaultEgressDevices(nil, []byte("00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe8000 00000009 00000000 00000000 00000003 ens5"))
	require.Equal(t, map[string]int{"ens5": 5}, selectedNICs(devices, v6, ""))
}
