package main

import (
	"context"
	"crypto/rand"
	"net"
	"os"
	"testing"
	"time"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
)

// Exercise the real transport with one synthetic frame. No SCM registration,
// credentials, driver, login or network access.
func TestLeasePipeWindows(t *testing.T) {
	u, e := windows.GetCurrentProcessToken().GetTokenUser()
	if e != nil {
		t.Fatal(e)
	}
	name := brokerPipe() + "-test-" + rand.Text()
	cfg := brokerConfig(u.User.Sid.String())
	// The synthetic server is the test process, not LocalSystem.
	cfg.SecurityDescriptor = "D:P(A;;GA;;;" + u.User.Sid.String() + ")"
	l, e := winio.ListenPipe(name, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		c, e := l.Accept()
		if e == nil {
			defer c.Close()
			c.SetDeadline(time.Now().Add(4 * time.Second))
			if pipePID(c, false) != uint32(os.Getpid()) {
				e = errLease
			} else if b, err := nextFrame(c, 8); err != nil || string(b) != "test" {
				e = errLease
			} else {
				finishBroker(c)
			}
		}
		done <- e
	}()
	c, e := winio.DialPipeAccess(ctx, name, windows.GENERIC_READ|windows.FILE_WRITE_DATA)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(4 * time.Second))
	if pipePID(c, true) != uint32(os.Getpid()) || sendFrame(c, []byte("test")) != nil {
		t.Fatal("peer identity or write failed")
	}
	if b, e := nextFrame(c, 1); e != nil || len(b) != 0 {
		t.Fatal("missing receipt", e)
	}
	c.Close()
	if e := <-done; e != nil {
		t.Fatal(e)
	}
}

func TestProcessIdentityAllowsElevatedDesktopPolicy(t *testing.T) {
	sid, e := processIdentity(uint32(os.Getpid()), true, true)
	if e != nil || sid == "" {
		t.Fatalf("elevated desktop identity was rejected: sid=%q err=%v", sid, e)
	}
}

func TestUpdateChannelDuringLease(t *testing.T) {
	if updatePipe() == brokerPipe() {
		t.Fatal("lease and control share a pipe")
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	cfg := brokerConfig(u.User.Sid.String())
	cfg.SecurityDescriptor = "D:P(A;;GA;;;" + u.User.Sid.String() + ")"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	suffix := "-test-" + rand.Text()
	connect := func(name string, handler func(net.Conn) bool) net.Conn {
		l, err := winio.ListenPipe(name+suffix, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go serveBrokerChannel(ctx, l, handler)
		c, err := winio.DialPipeAccess(ctx, name+suffix, windows.GENERIC_READ|windows.FILE_WRITE_DATA)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(4 * time.Second))
		return c
	}
	active := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	connect(brokerPipe(), func(net.Conn) bool { close(active); <-release; return false })
	select {
	case <-active:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	c := connect(updatePipe(), func(c net.Conn) bool { sendFrame(c, []byte{2}); return false })
	if b, e := nextFrame(c, 1); e != nil || len(b) != 1 || b[0] != 2 {
		t.Fatal("update blocked by lease", e)
	}
}
