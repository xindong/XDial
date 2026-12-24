package main

import (
	"context"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sslcon/auth"
	"sslcon/session"
)

// Keep test roots and the process-wide login transport in a test child.
func TestAccountCancel(t *testing.T) {
	if os.Getenv("XDIAL_CANCEL_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAccountCancel$", "-test.timeout=25s")
		cmd.Env = append(os.Environ(), "XDIAL_CANCEL_CHILD=1", "GODEBUG=x509usefallbackroots=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	root := httptest.NewTLSServer(http.NotFoundHandler())
	buildRevision = strings.Repeat("a", 40)
	buildVersion, buildNumber, buildDisplay = "0.1.0", "1000335", "213.1"
	roots := x509.NewCertPool()
	roots.AddCert(root.Certificate())
	root.Close()
	x509.SetFallbackRoots(roots)
	for _, stage := range []string{"TLS", "initial-form", "username-only"} {
		t.Run(stage, func(t *testing.T) {
			started := make(chan struct{}, 1)
			released := make(chan struct{})
			var addr string
			var calls atomic.Int32
			var want int32
			if stage == "TLS" {
				ln, err := net.Listen("tcp4", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				addr = ln.Addr().String()
				go func() {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					defer c.Close()
					c.SetDeadline(time.Now().Add(6 * time.Second))
					var b [1]byte
					if _, err := io.ReadFull(c, b[:]); err != nil {
						return
					}
					started <- struct{}{}
					io.Copy(io.Discard, c)
					close(released)
				}()
			} else {
				want = 1
				if stage == "username-only" {
					want = 2
				}
				srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.UserAgent() != "AnyConnect XDial/0.1.0 (Windows)" || r.Header.Get("X-AnyConnect-Identifier-DeviceType") != "PC" || r.Header.Get("X-AnyConnect-Identifier-Platform") != "" {
						t.Error("unexpected Wintun client identity")
					}
					n := calls.Add(1)
					body, _ := io.ReadAll(io.LimitReader(r.Body, 16384))
					if r.Method != "POST" || strings.Contains(string(body), "synthetic-password") || n > want {
						t.Error("unexpected form submission")
						w.WriteHeader(403)
						return
					}
					if n < want {
						io.WriteString(w, "<config-auth type=\"auth-request\"><auth><form action=\"/auth\"><input name=\"username\" type=\"text\"/></form></auth></config-auth>")
						return
					}
					started <- struct{}{}
					select {
					case <-r.Context().Done():
						close(released)
					case <-time.After(6 * time.Second):
						t.Error("stalled request did not close")
					}
				}))
				defer srv.Close()
				addr = srv.Listener.Addr().String()
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := make(chan loginResult, 1)
			go func() { result <- connectAccount(ctx, addr, "synthetic-user", "synthetic-password") }()
			select {
			case <-started:
			case <-result:
				t.Fatal("handshake ended early")
			case <-time.After(4 * time.Second):
				t.Fatal("missing handshake")
			}
			cancel()
			cancel()
			select {
			case r := <-result:
				if r.session != nil {
					r.session.close()
					t.Fatal("late success")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("cancel did not interrupt handshake")
			}
			select {
			case <-released:
			case <-time.After(2 * time.Second):
				t.Fatal("gateway still connected")
			}
			if calls.Load() != want || auth.Conn != nil || auth.BufR != nil || auth.WebVpnCookie != "" || session.Sess.SessionToken != "" || session.Sess.CSess != nil || !accountOwner.TryLock() {
				t.Fatal("unexpected submission or residual login state")
			}
			accountOwner.Unlock()
		})
	}
}

func TestTransportSourceWithoutGateway(t *testing.T) {
	for _, source := range []string{"127.0.0.1", "192.0.2.17"} {
		if got := transportInterface(&net.TCPAddr{IP: net.ParseIP(source)}); got.Ip4 != source || got.Gateway != "" {
			t.Fatal("wrong transport source", got)
		}
	}
}
