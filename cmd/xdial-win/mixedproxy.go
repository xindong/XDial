//go:build windows

package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type upstreamSOCKS struct {
	addr     string
	username string
	password string
}

// MixedProxyServer exposes a single loopback port supporting both HTTP/HTTPS
// proxy (CONNECT & plain HTTP) and SOCKS5 (TCP CONNECT & UDP ASSOCIATE) without
// requiring authentication from local applications. All traffic is forwarded to
// XDial's internal authenticated loopback SOCKS5 inbound inside sing-box.
type MixedProxyServer struct {
	mu       sync.RWMutex
	listener net.Listener
	addr     string
	upstream *upstreamSOCKS
	closed   bool

	activeConns atomic.Int64
	bytesUp     atomic.Int64
	bytesDown   atomic.Int64
}

func NewMixedProxyServer() *MixedProxyServer {
	return &MixedProxyServer{}
}

func (s *MixedProxyServer) Start(listenAddr string, upstream upstreamSOCKS) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.listener != nil && s.addr == listenAddr && !s.closed {
		up := upstream
		s.upstream = &up
		return s.listener.Addr().String(), nil
	}
	if s.listener != nil {
		_ = s.listener.Close()
		s.listener = nil
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return "", fmt.Errorf("listen local proxy %s: %w", listenAddr, err)
	}
	up := upstream
	s.listener = ln
	s.addr = listenAddr
	s.upstream = &up
	s.closed = false

	go s.acceptLoop(ln)
	return ln.Addr().String(), nil
}

func (s *MixedProxyServer) UpdateUpstream(upstream upstreamSOCKS) {
	s.mu.Lock()
	up := upstream
	s.upstream = &up
	s.mu.Unlock()
}

func (s *MixedProxyServer) Stop() error {
	s.mu.Lock()
	s.closed = true
	s.upstream = nil
	ln := s.listener
	s.listener = nil
	s.addr = ""
	s.mu.Unlock()
	if ln != nil {
		return ln.Close()
	}
	return nil
}

func (s *MixedProxyServer) ListenAddr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

func (s *MixedProxyServer) Stats() (active, up, down int64) {
	return s.activeConns.Load(), s.bytesUp.Load(), s.bytesDown.Load()
}

func (s *MixedProxyServer) ResetTraffic() {
	s.bytesUp.Store(0)
	s.bytesDown.Store(0)
}

func (s *MixedProxyServer) currentUpstream() (upstreamSOCKS, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.upstream == nil {
		return upstreamSOCKS{}, false
	}
	return *s.upstream, true
}

func (s *MixedProxyServer) acceptLoop(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(25 * time.Millisecond)
			continue
		}
		go s.handleConn(conn)
	}
}

func (s *MixedProxyServer) handleConn(conn net.Conn) {
	s.activeConns.Add(1)
	defer func() {
		s.activeConns.Add(-1)
		_ = conn.Close()
	}()

	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	br := bufio.NewReaderSize(conn, 16*1024)
	first, err := br.Peek(1)
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	if first[0] == 0x05 {
		s.handleSOCKS5(conn, br)
		return
	}
	s.handleHTTP(conn, br)
}

func (s *MixedProxyServer) handleHTTP(client net.Conn, br *bufio.Reader) {
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}

	up, ok := s.currentUpstream()
	if !ok {
		_, _ = io.WriteString(client, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}

	if strings.EqualFold(req.Method, http.MethodConnect) {
		target := req.Host
		if target == "" {
			target = req.URL.Host
		}
		if _, _, err := net.SplitHostPort(target); err != nil {
			target = net.JoinHostPort(target, "443")
		}
		remote, err := dialUpstreamSOCKS5(up, target)
		if err != nil {
			_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			return
		}
		defer remote.Close()

		if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		s.relay(client, br, remote)
		return
	}

	// Plain HTTP proxy request (e.g. GET http://example.com/path HTTP/1.1)
	host := req.URL.Host
	if host == "" {
		host = req.Host
	}
	if host == "" {
		_, _ = io.WriteString(client, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	target := host
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "80")
	}

	remote, err := dialUpstreamSOCKS5(up, target)
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	defer remote.Close()

	// Convert proxy-form URI into origin-form request for the target server.
	req.RequestURI = ""
	req.URL.Scheme = ""
	req.URL.Host = ""
	if req.URL.Path == "" {
		req.URL.Path = "/"
	}
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Proxy-Authorization")
	req.Header.Set("Connection", "close")
	if req.Host == "" {
		req.Host = host
	}

	cw := &countingWriter{w: remote, counter: &s.bytesUp}
	if err := req.Write(cw); err != nil {
		return
	}
	_, _ = io.Copy(&countingWriter{w: client, counter: &s.bytesDown}, remote)
}

func (s *MixedProxyServer) handleSOCKS5(client net.Conn, br *bufio.Reader) {
	// Client greeting: VER(1) NMETHODS(1) METHODS(NMETHODS)
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(br, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(br, methods); err != nil {
		return
	}
	// Accept NO AUTH (0x00)
	if _, err := client.Write([]byte{0x05, 0x00}); err != nil {
		return
	}

	// Request: VER(1) CMD(1) RSV(1) ATYP(1) DST.ADDR DST.PORT
	reqHdr := make([]byte, 4)
	if _, err := io.ReadFull(br, reqHdr); err != nil || reqHdr[0] != 0x05 {
		return
	}
	cmd := reqHdr[1]
	atyp := reqHdr[3]
	dstAddr, rawAddr, err := readSOCKS5Address(br, atyp)
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	up, ok := s.currentUpstream()
	if !ok {
		_, _ = client.Write([]byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	switch cmd {
	case 0x01: // TCP CONNECT
		remote, err := dialUpstreamSOCKS5Raw(up, 0x01, rawAddr)
		if err != nil {
			_, _ = client.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
			return
		}
		defer remote.Close()
		_, _ = client.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
		s.relay(client, br, remote)
	case 0x03: // UDP ASSOCIATE
		_ = dstAddr
		s.handleSOCKS5UDPAssociate(client, br, up)
	default:
		_, _ = client.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
	}
}

func (s *MixedProxyServer) handleSOCKS5UDPAssociate(client net.Conn, br *bufio.Reader, up upstreamSOCKS) {
	// Open authenticated UDP ASSOCIATE control connection to sing-box's internal SOCKS5.
	upCtrl, upUDPAddr, err := dialUpstreamSOCKS5UDP(up)
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upCtrl.Close()

	clientUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer clientUDP.Close()

	upUDP, err := net.DialUDP("udp", nil, upUDPAddr)
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upUDP.Close()

	localAddr := clientUDP.LocalAddr().(*net.UDPAddr)
	reply := []byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, byte(localAddr.Port >> 8), byte(localAddr.Port)}
	if _, err := client.Write(reply); err != nil {
		return
	}

	var peerMu sync.RWMutex
	var clientPeer *net.UDPAddr
	done := make(chan struct{})

	// Client -> Upstream UDP
	go func() {
		buf := make([]byte, 65535)
		for {
			n, addr, err := clientUDP.ReadFromUDP(buf)
			if err != nil {
				return
			}
			peerMu.Lock()
			clientPeer = addr
			peerMu.Unlock()
			s.bytesUp.Add(int64(n))
			if _, err := upUDP.Write(buf[:n]); err != nil {
				return
			}
		}
	}()

	// Upstream -> Client UDP
	go func() {
		buf := make([]byte, 65535)
		for {
			n, err := upUDP.Read(buf)
			if err != nil {
				return
			}
			peerMu.RLock()
			peer := clientPeer
			peerMu.RUnlock()
			if peer == nil {
				continue
			}
			s.bytesDown.Add(int64(n))
			if _, err := clientUDP.WriteToUDP(buf[:n], peer); err != nil {
				return
			}
		}
	}()

	// Keep UDP association alive until either TCP control connection closes.
	go func() {
		_, _ = io.Copy(io.Discard, upCtrl)
		close(done)
	}()
	buf := make([]byte, 16)
	for {
		_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, err := br.Read(buf)
		select {
		case <-done:
			return
		default:
		}
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
	}
}

func (s *MixedProxyServer) relay(client net.Conn, clientReader io.Reader, remote net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		_, _ = io.Copy(&countingWriter{w: remote, counter: &s.bytesUp}, clientReader)
		if tc, ok := remote.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()

	go func() {
		defer wg.Done()
		_, _ = io.Copy(&countingWriter{w: client, counter: &s.bytesDown}, remote)
		if tc, ok := client.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()

	wg.Wait()
}

type countingWriter struct {
	w       io.Writer
	counter *atomic.Int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 {
		c.counter.Add(int64(n))
	}
	return n, err
}

func readSOCKS5Address(r io.Reader, atyp byte) (string, []byte, error) {
	switch atyp {
	case 0x01: // IPv4
		buf := make([]byte, 6)
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", nil, err
		}
		ip := net.IP(buf[:4]).String()
		port := binary.BigEndian.Uint16(buf[4:6])
		raw := append([]byte{0x01}, buf...)
		return net.JoinHostPort(ip, strconv.Itoa(int(port))), raw, nil
	case 0x03: // Domain
		lenBuf := make([]byte, 1)
		if _, err := io.ReadFull(r, lenBuf); err != nil {
			return "", nil, err
		}
		dlen := int(lenBuf[0])
		buf := make([]byte, dlen+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", nil, err
		}
		host := string(buf[:dlen])
		port := binary.BigEndian.Uint16(buf[dlen:])
		raw := make([]byte, 0, 2+dlen+2)
		raw = append(raw, 0x03, lenBuf[0])
		raw = append(raw, buf...)
		return net.JoinHostPort(host, strconv.Itoa(int(port))), raw, nil
	case 0x04: // IPv6
		buf := make([]byte, 18)
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", nil, err
		}
		ip := net.IP(buf[:16]).String()
		port := binary.BigEndian.Uint16(buf[16:18])
		raw := append([]byte{0x04}, buf...)
		return net.JoinHostPort(ip, strconv.Itoa(int(port))), raw, nil
	default:
		return "", nil, fmt.Errorf("unsupported SOCKS5 address type %d", atyp)
	}
}

func encodeSOCKS5Address(target string) ([]byte, error) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return nil, fmt.Errorf("invalid port %q", portStr)
	}
	var raw []byte
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			raw = append(raw, 0x01)
			raw = append(raw, ip4...)
		} else {
			raw = append(raw, 0x04)
			raw = append(raw, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			return nil, fmt.Errorf("domain too long: %s", host)
		}
		raw = append(raw, 0x03, byte(len(host)))
		raw = append(raw, []byte(host)...)
	}
	raw = append(raw, byte(port>>8), byte(port))
	return raw, nil
}

func dialUpstreamSOCKS5(up upstreamSOCKS, target string) (net.Conn, error) {
	rawAddr, err := encodeSOCKS5Address(target)
	if err != nil {
		return nil, err
	}
	return dialUpstreamSOCKS5Raw(up, 0x01, rawAddr)
}

func dialUpstreamSOCKS5Raw(up upstreamSOCKS, cmd byte, rawAddr []byte) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", up.addr, 10*time.Second)
	if err != nil {
		return nil, err
	}
	if _, err := socks5HandshakeAndRequest(conn, up, cmd, rawAddr); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func dialUpstreamSOCKS5UDP(up upstreamSOCKS) (net.Conn, *net.UDPAddr, error) {
	conn, err := net.DialTimeout("tcp", up.addr, 10*time.Second)
	if err != nil {
		return nil, nil, err
	}
	rawZero := []byte{0x01, 0, 0, 0, 0, 0, 0}
	bndAddr, err := socks5HandshakeAndRequest(conn, up, 0x03, rawZero)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	udpAddr, err := net.ResolveUDPAddr("udp", bndAddr)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if udpAddr.IP == nil || udpAddr.IP.IsUnspecified() {
		udpAddr.IP = net.IPv4(127, 0, 0, 1)
	}
	return conn, udpAddr, nil
}

func socks5HandshakeAndRequest(conn net.Conn, up upstreamSOCKS, cmd byte, rawAddr []byte) (string, error) {
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	defer conn.SetDeadline(time.Time{})

	if up.username != "" {
		if _, err := conn.Write([]byte{0x05, 0x01, 0x02}); err != nil {
			return "", err
		}
		resp := make([]byte, 2)
		if _, err := io.ReadFull(conn, resp); err != nil {
			return "", err
		}
		if resp[0] != 0x05 || resp[1] != 0x02 {
			return "", fmt.Errorf("upstream SOCKS5 rejected username/password auth (method=%d)", resp[1])
		}
		auth := make([]byte, 0, 3+len(up.username)+len(up.password))
		auth = append(auth, 0x01, byte(len(up.username)))
		auth = append(auth, []byte(up.username)...)
		auth = append(auth, byte(len(up.password)))
		auth = append(auth, []byte(up.password)...)
		if _, err := conn.Write(auth); err != nil {
			return "", err
		}
		authResp := make([]byte, 2)
		if _, err := io.ReadFull(conn, authResp); err != nil {
			return "", err
		}
		if authResp[1] != 0x00 {
			return "", fmt.Errorf("upstream SOCKS5 auth failed (status=%d)", authResp[1])
		}
	} else {
		if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
			return "", err
		}
		resp := make([]byte, 2)
		if _, err := io.ReadFull(conn, resp); err != nil {
			return "", err
		}
		if resp[0] != 0x05 || resp[1] != 0x00 {
			return "", fmt.Errorf("upstream SOCKS5 rejected no-auth (method=%d)", resp[1])
		}
	}

	req := make([]byte, 0, 3+len(rawAddr))
	req = append(req, 0x05, cmd, 0x00)
	req = append(req, rawAddr...)
	if _, err := conn.Write(req); err != nil {
		return "", err
	}

	repHdr := make([]byte, 4)
	if _, err := io.ReadFull(conn, repHdr); err != nil {
		return "", err
	}
	if repHdr[0] != 0x05 || repHdr[1] != 0x00 {
		return "", fmt.Errorf("upstream SOCKS5 request failed (rep=%d)", repHdr[1])
	}
	bndAddr, _, err := readSOCKS5Address(conn, repHdr[3])
	if err != nil {
		return "", err
	}
	return bndAddr, nil
}
