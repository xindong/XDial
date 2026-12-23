//go:build with_gvisor && !windows

package libbox

import (
	"net"
	"runtime"
	"runtime/debug"
	"strconv"
	"testing"
	"time"

	"github.com/sagernet/gvisor/pkg/tcpip"
	"github.com/sagernet/sing-box/option"
	singtun "github.com/sagernet/sing-tun"
	M "github.com/sagernet/sing/common/metadata"
)

// An iOS PacketTunnel extension is killed near 50 MiB, and video apps keep
// more than a hundred QUIC sockets open at once. An idle Direct UDP flow
// therefore must not pin buffers sized for the largest possible datagram.
func TestDirectUDPFlowMemoryStaysBounded(t *testing.T) {
	const flows = 200
	// About 55 KiB today, more under -race; one pinned 64 KiB buffer exceeds this.
	const maxBytesPerFlow = 112 << 10

	iface, hostIP := discoverGlobalUnicastIPv4Interface(t)
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: hostIP.AsSlice()})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go func() {
		var buffer [2048]byte
		for {
			n, from, err := server.ReadFromUDP(buffer[:])
			if err != nil {
				return
			}
			_, _ = server.WriteToUDP(buffer[:n], from)
		}
	}()
	destination := M.SocksaddrFromNet(server.LocalAddr())

	device := newFakeGVisorTun(4064)
	instance := New(nil)
	instance.SetTunOpener(func(*singtun.Options, option.TunPlatformOptions) (singtun.Tun, error) {
		return device, nil
	})
	instance.SetDefaultInterface(iface.Name, iface.Index)
	if err := instance.SetNetworkInterfaces(`[{"name":` + strconv.Quote(iface.Name) + `,"index":` +
		strconv.Itoa(iface.Index) + `,"type":"wifi"}]`); err != nil {
		t.Fatal(err)
	}
	if err := instance.StartStandalone(`{
		"log":{"disabled":true},
		"inbounds":[{"type":"tun","tag":"tun-in","address":["198.18.0.1/15"],"mtu":4064,"stack":"gvisor"}],
		"outbounds":[{"type":"direct","tag":"direct"}],
		"route":{"rules":[{"action":"sniff"}],"final":"direct"}
	}`); err != nil {
		t.Fatal(err)
	}
	defer instance.Stop()

	client := tcpip.AddrFrom4([4]byte{198, 18, 0, 10})
	open := func(port uint16) {
		device.injectInbound(buildUDPPacket(client, tcpip.AddrFrom4(destination.Addr.As4()), port, destination.Port, []byte("ping")))
		readTUNUDP(t, device, port, 5*time.Second)
	}
	liveHeap := func() uint64 {
		debug.FreeOSMemory()
		debug.FreeOSMemory() // the second cycle drops sync.Pool victims
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc + stats.StackInuse
	}

	open(40000) // one-time setup is not a per-flow cost
	before := liveHeap()
	for index := range flows {
		open(uint16(40001 + index))
	}
	perFlow := (int64(liveHeap()) - int64(before)) / flows
	t.Logf("live memory per idle Direct UDP flow: %d KiB", perFlow>>10)
	if perFlow > maxBytesPerFlow {
		t.Fatalf("idle Direct UDP flow holds %d KiB, want at most %d KiB", perFlow>>10, maxBytesPerFlow>>10)
	}
}
