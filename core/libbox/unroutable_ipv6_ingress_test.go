//go:build with_gvisor && !windows

package libbox

import (
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sagernet/gvisor/pkg/tcpip"
	"github.com/sagernet/gvisor/pkg/tcpip/header"
	"github.com/sagernet/sing-box/option"
	tun "github.com/sagernet/sing-tun"
)

// underlayRouteStub decides the kernel's answer for every outbound socket
// without depending on the host's own IPv6 connectivity.
type underlayRouteStub struct{ result atomic.Uintptr }

func (s *underlayRouteStub) ProtectSocket(int) error { return syscall.Errno(s.result.Load()) }

func buildTCP6Segment(src, dst tcpip.Address, srcPort uint16, seq, ack uint32, flags header.TCPFlags, payload []byte) []byte {
	length := header.TCPMinimumSize + len(payload)
	packet := make([]byte, header.IPv6MinimumSize+length)
	header.IPv6(packet).Encode(&header.IPv6Fields{
		PayloadLength:     uint16(length),
		TransportProtocol: header.TCPProtocolNumber,
		HopLimit:          64,
		SrcAddr:           src,
		DstAddr:           dst,
	})
	tcp := header.TCP(packet[header.IPv6MinimumSize:])
	copy(tcp[header.TCPMinimumSize:], payload)
	tcp.Encode(&header.TCPFields{
		SrcPort: srcPort, DstPort: 443, SeqNum: seq, AckNum: ack,
		DataOffset: header.TCPMinimumSize, Flags: flags, WindowSize: 0xffff,
	})
	partial := header.PseudoHeaderChecksum(header.TCPProtocolNumber, src, dst, uint16(length))
	for i := 0; i < len(payload); i += 2 {
		word := uint32(payload[i]) << 8
		if i+1 < len(payload) {
			word |= uint32(payload[i+1])
		}
		sum := uint32(partial) + word
		partial = uint16(sum) + uint16(sum>>16)
	}
	tcp.SetChecksum(^tcp.CalculateChecksum(partial))
	return packet
}

// TestUnroutableIPv6RetriesAreRefusedBeforeAccept covers both TUN entry points:
// iOS opens the TUN in the data Box, Android keeps it in the stable ingress.
// Rules usually select Direct through a line group, which takes over the flow.
func TestUnroutableIPv6RetriesAreRefusedBeforeAccept(t *testing.T) {
	const configJSON = `{"inbounds":[{"type":"tun","tag":"tun-in","stack":"gvisor","address":["198.18.0.1/30","fd00::1/126"],"mtu":1500}],
		"log":{"disabled":true},"outbounds":[{"type":"direct","tag":"direct"},{"type":"trojan","tag":"company","server":"192.0.2.20","server_port":443,"password":"test"},
			{"type":"selector","tag":"group","outbounds":["direct","company"]}],
		"route":{"rules":[{"action":"sniff","timeout":"50ms"}],"final":"group","auto_detect_interface":true}}`
	for name, stable := range map[string]bool{"data box": false, "stable ingress": true} {
		t.Run(name, func(t *testing.T) {
			route := &underlayRouteStub{}
			route.result.Store(uintptr(syscall.EHOSTUNREACH))
			device := newFakeGVisorTun(1500)
			l := New(nil)
			l.SetTunOpener(func(*tun.Options, option.TunPlatformOptions) (tun.Tun, error) { return device, nil })
			// An index the host does not have keeps its real interfaces out of the
			// result; only interfaces reported as up are dialed through.
			if err := l.SetNetworkInterfaces(`[{"name":"test0","index":999999,"type":"wifi","facts":{"mtu":1500,"flags":17,"addresses":["192.0.2.10/24"]}}]`); err != nil {
				t.Fatal(err)
			}
			l.SetDefaultInterface("test0", 999999)
			if err := l.SetSocketProtector(route); err != nil {
				t.Fatal(err)
			}
			if err := l.SetStablePacketIngress(stable); err != nil {
				t.Fatal(err)
			}
			if err := l.StartStandalone(configJSON); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { l.Stop() })

			client := tcpip.AddrFrom16([16]byte{0xfd, 15: 2})
			server := tcpip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 15: 1})
			reply := func(port uint16, wanted header.TCPFlags) header.TCP {
				t.Helper()
				deadline := time.Now().Add(3 * time.Second)
				for {
					// Accepted flows answer through the gVisor link endpoint; the
					// forward dispatcher writes refusals straight to the device.
					var data []byte
					select {
					case data = <-device.written:
					default:
						packet := device.ep.Read()
						if packet == nil {
							if time.Now().After(deadline) {
								t.Fatalf("no TCP reply with flags %v on port %d", wanted, port)
							}
							time.Sleep(time.Millisecond)
							continue
						}
						data = append(data, packet.ToView().AsSlice()...)
						packet.DecRef()
					}
					if header.IPVersion(data) != header.IPv6Version || header.IPv6(data).TransportProtocol() != header.TCPProtocolNumber {
						continue
					}
					tcp := header.TCP(data[header.IPv6MinimumSize:])
					if tcp.DestinationPort() == port && tcp.Flags()&(header.TCPFlagSyn|header.TCPFlagFin|header.TCPFlagRst) != 0 {
						if tcp.Flags()&wanted == 0 {
							t.Fatalf("port %d got flags %v, want %v", port, tcp.Flags(), wanted)
						}
						return tcp
					}
				}
			}
			syn := func(port uint16) {
				device.injectInbound(buildTCP6Segment(client, server, port, 100, 0, header.TCPFlagSyn, nil))
			}

			// The first attempt is accepted so that sniffing can decide its Line.
			syn(50001)
			accepted := reply(50001, header.TCPFlagSyn)
			device.injectInbound(buildTCP6Segment(client, server, 50001, 101, accepted.SequenceNumber()+1, header.TCPFlagAck|header.TCPFlagPsh, []byte("not tls!")))
			reply(50001, header.TCPFlagFin|header.TCPFlagRst)
			// The failure is recorded as the first connection finishes closing.
			time.Sleep(100 * time.Millisecond)

			syn(50002)
			reply(50002, header.TCPFlagRst)

			// Another group member may reach the address.
			if err := l.SelectOutbound("group", "company"); err != nil {
				t.Fatal(err)
			}
			syn(50003)
			reply(50003, header.TCPFlagSyn)
			if err := l.SelectOutbound("group", "direct"); err != nil {
				t.Fatal(err)
			}
			syn(50004)
			reply(50004, header.TCPFlagRst)

			// Once the Underlay no longer reports "no route", nothing is refused.
			route.result.Store(uintptr(syscall.EPERM))
			syn(50005)
			reply(50005, header.TCPFlagSyn)
		})
	}
}
