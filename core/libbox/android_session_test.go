//go:build !windows

package libbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kafeifei/xdial/core/engine"
)

type androidLookupFunc func(string, *AndroidServerAnswer) AndroidLookupCancel

func (f androidLookupFunc) LookupIPv4(host string, answer *AndroidServerAnswer) AndroidLookupCancel {
	return f(host, answer)
}

type androidCancelFunc func()

func (f androidCancelFunc) Cancel() { f() }

func TestAndroidServerUsesBoundResolver(t *testing.T) {
	l := New(nil)
	calls := 0
	resolver := androidLookupFunc(func(host string, answer *AndroidServerAnswer) AndroidLookupCancel {
		calls++
		if host != "gateway.example.invalid" {
			t.Fatalf("unexpected host %q", host)
		}
		answer.Success("2001:db8::1 192.0.2.21 192.0.2.22")
		return nil
	})
	ip, err := l.resolveAndroidServer("https://gateway.example.invalid:9443/path", resolver)
	if err != nil || ip != "192.0.2.21" || calls != 1 {
		t.Fatalf("ip=%q err=%v calls=%d", ip, err, calls)
	}
	if ip, err = l.resolveAndroidServer("https://192.0.2.10:443", resolver); err != nil || ip != "192.0.2.10" {
		t.Fatalf("%q %v", ip, err)
	}
	for _, literal := range []string{"https://[2001:db8::1]", "[fe80::1%7]:443"} {
		if _, err = l.resolveAndroidServer(literal, resolver); err == nil {
			t.Fatal("sslcon IPv4 constraint bypassed")
		}
	}
	if calls != 1 {
		t.Fatal("literal invoked DNS")
	}
	if _, err = l.resolveAndroidServer("localhost", nil); err == nil {
		t.Fatal("unbound lookup used a default resolver")
	}
}

func TestAndroidServerWithoutResolverFailsClosed(t *testing.T) {
	_, err := resolveAndroidServerContext(context.Background(), "gateway.example.invalid", nil)
	var failure redactedFailure
	if err == nil || !errors.As(err, &failure) || failure.cause == nil || !strings.Contains(failure.cause.Error(), "bound Android resolver unavailable") {
		t.Fatalf("unbound lookup did not fail closed: %v", err)
	}
}

func TestAnyConnectSessionLeaseSerializesOwners(t *testing.T) {
	if err := acquireAnyConnectSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer releaseAnyConnectSession()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := acquireAnyConnectSession(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second owner acquired the session lease: %v", err)
	}
}

func TestAnyConnectFactoryCancellationWhileQueued(t *testing.T) {
	if err := acquireAnyConnectSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := New(nil).createAnyConnectRuntimeCapabilityContext(ctx, engine.VPNConfig{})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("queued factory returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("queued factory did not honor cancellation")
	}
	releaseAnyConnectSession()
	if err := acquireAnyConnectSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	releaseAnyConnectSession()
}

const androidVPNLookupProfile = `{"lines":[{"id":"vpn","type":"vpn","enabled":true,"vpn_server":"https://gateway.example.invalid","vpn_username":"fixture","vpn_password":"fixture"}],"scenarios":[{"id":"s","default_line_id":"vpn"}],"active_scenario_id":"s"}`

func TestAndroidServerFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply func(*AndroidServerAnswer)
		retry bool
	}{
		{"temporary", func(a *AndroidServerAnswer) { a.Failure(false) }, true},
		{"NXDOMAIN", func(a *AndroidServerAnswer) { a.Failure(true) }, false},
		{"no IPv4", func(a *AndroidServerAnswer) { a.Success("2001:db8::1") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			result := New(nil).StartAndroidSessionResult(androidVPNLookupProfile, "{}", androidLookupFunc(func(host string, answer *AndroidServerAnswer) AndroidLookupCancel {
				called = true
				tc.reply(answer)
				return nil
			}))
			if !called || result.Message == "" || result.Retryable != tc.retry || strings.Contains(result.Detail, "gateway") {
				t.Fatalf("unexpected result %+v", result)
			}
		})
	}
}

func TestAndroidServerCancelAndLateReply(t *testing.T) {
	l := New(nil)
	started := make(chan *AndroidServerAnswer, 1)
	cancelled := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := l.resolveAndroidServer("gateway.example.invalid", androidLookupFunc(func(_ string, answer *AndroidServerAnswer) AndroidLookupCancel {
			started <- answer
			return androidCancelFunc(func() { close(cancelled) })
		}))
		done <- err
	}()
	var stale *AndroidServerAnswer
	select {
	case stale = <-started:
	case <-time.After(time.Second):
		t.Fatal("lookup never started")
	}
	l.CancelPreparation()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || startupResult("", err).Retryable {
			t.Fatalf("unexpected cancellation %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("stop did not interrupt the lookup")
	}
	select {
	case <-cancelled:
	default:
		t.Fatal("platform query not cancelled")
	}
	ip, err := l.resolveAndroidServer("gateway.example.invalid", androidLookupFunc(func(_ string, answer *AndroidServerAnswer) AndroidLookupCancel {
		stale.Success("192.0.2.1")
		stale.Failure(false)
		answer.Success("192.0.2.2")
		return nil
	}))
	if err != nil || ip != "192.0.2.2" {
		t.Fatalf("stale answer reused: %q %v", ip, err)
	}
}

func TestAndroidServerSwitchDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	cancelled := false
	_, err := resolveAndroidServerContext(ctx, "gateway.example.invalid", androidLookupFunc(func(string, *AndroidServerAnswer) AndroidLookupCancel {
		return androidCancelFunc(func() { cancelled = true })
	}))
	if !cancelled || !errors.Is(err, context.DeadlineExceeded) || !startupResult("", err).Retryable {
		t.Fatalf("deadline not propagated: %v", err)
	}
}
