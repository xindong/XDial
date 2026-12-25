package engine

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestHumanizeVPNErrorClassifiesAnyConnect401Accurately(t *testing.T) {
	t.Run("rejected session 401 is not misclassified as bad credentials", func(t *testing.T) {
		for _, raw := range []string{
			"AnyConnect connect: tunnel negotiation failed 401 Cookie is not acceptable",
			"anyconnect dial: AnyConnect connect: tunnel negotiation failed 401 Cookie is not acceptable",
			"tunnel negotiation failed 401 Cookie is not acceptable",
			"AnyConnect connect: tunnel negotiation failed 401",
		} {
			got := humanizeVPNError(errors.New(raw), "vpn.example.com")
			if got == "用户名或密码错误" {
				t.Fatalf("%q misclassified as wrong credentials", raw)
			}
			if !strings.Contains(got, "VPN 网关拒绝了本次连接") {
				t.Fatalf("%q: got %q, want gateway rejection title", raw, got)
			}
			if !strings.Contains(got, "同一账号同时连接的设备数可能已达上限") {
				t.Fatalf("%q: got %q, want concurrent device limit guidance", raw, got)
			}
			if !strings.Contains(got, raw) {
				t.Fatalf("%q: got %q, want original diagnostic detail preserved", raw, got)
			}
		}
	})

	t.Run("missing session token is distinguished from bad credentials", func(t *testing.T) {
		raw := "AnyConnect connect: authentication completed without a session token"
		got := humanizeVPNError(errors.New(raw), "vpn.example.com")
		if got == "用户名或密码错误" {
			t.Fatalf("%q misclassified as wrong credentials", raw)
		}
		if !strings.Contains(got, "VPN 登录后未取得会话凭据") {
			t.Fatalf("got %q, want missing token message", got)
		}
		if !strings.Contains(got, raw) {
			t.Fatalf("got %q, want original diagnostic detail preserved", got)
		}
	})

	t.Run("genuine login auth failures still report wrong credentials", func(t *testing.T) {
		for _, raw := range []string{
			"AnyConnect connect: Login failed.",
			"AnyConnect connect: login failed",
			"AnyConnect connect: auth error 401 Unauthorized",
		} {
			got := humanizeVPNError(errors.New(raw), "vpn.example.com")
			if got != "用户名或密码错误" {
				t.Fatalf("%q: got %q, want 用户名或密码错误", raw, got)
			}
		}
	})

	t.Run("unrelated 401 or non-401 tunnel failures are not misclassified", func(t *testing.T) {
		for _, raw := range []string{
			"subscription returned 401 Unauthorized",
			"AnyConnect connect: tunnel negotiation failed 403 Forbidden",
			"AnyConnect connect: tunnel negotiation failed 4010",
		} {
			got := humanizeVPNError(errors.New(raw), "vpn.example.com")
			want := "AnyConnect 连接失败：" + raw
			if got != want {
				t.Fatalf("%q: got %q, want %q", raw, got, want)
			}
		}
	})
}

func TestSOCKSAddrConcurrentWithListenerLifecycle(t *testing.T) {
	e := New(t.TempDir(), t.TempDir(), nil)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 100; j++ {
			if _, err := e.startSOCKS(nil); err != nil {
				t.Errorf("start SOCKS: %v", err)
				return
			}
			e.SOCKSAddr()
			e.closeSOCKSListener()
		}
	}()
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				e.SOCKSAddr()
			}
		}()
	}
	wg.Wait()
}
