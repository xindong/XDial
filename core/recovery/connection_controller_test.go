package recovery

import (
	"encoding/json"
	"testing"
)

func connectionSnapshot(c *ConnectionController) connectionState {
	var s connectionState
	_ = json.Unmarshal([]byte(c.Snapshot()), &s)
	return s
}
func TestConnectionIntentEpochAndLateCallbacks(t *testing.T) {
	c := NewConnectionController()
	c.RequestConnection(true)
	if c.NextAttempt(0) != 0 || connectionSnapshot(c).Phase != "waiting_network" {
		t.Fatal(c.Snapshot())
	}
	c.ObserveUnderlay("network-a")
	first := c.NextAttempt(0)
	if first == 0 || c.NextAttempt(0) != 0 {
		t.Fatal("attempt must be leased once")
	}
	c.ObserveUnderlay("network-b")
	second := c.NextAttempt(0)
	c.CompleteAttempt(first, true, false, 0)
	if connectionSnapshot(c).Phase != "connecting" {
		t.Fatal("stale completion applied")
	}
	c.CompleteAttempt(second, true, false, 0)
	if connectionSnapshot(c).Phase != "connected" {
		t.Fatal(c.Snapshot())
	}
	c.ObserveUnderlay("")
	if connectionSnapshot(c).Phase != "waiting_network" {
		t.Fatal(c.Snapshot())
	}
	c.RequestConnection(false)
	c.ObserveUnderlay("network-c")
	c.CompleteAttempt(second, true, false, 0)
	if c.NextAttempt(0) != 0 || connectionSnapshot(c).Phase != "disconnected" {
		t.Fatal("user disconnect must win", c.Snapshot())
	}
}
func TestConnectionBoundedBackoffAndFatalFailure(t *testing.T) {
	c := NewConnectionController()
	c.ObserveUnderlay("a")
	c.RequestConnection(true)
	now := int64(0)
	for attempt := 0; attempt <= RetryLimit; attempt++ {
		epoch := c.NextAttempt(now)
		if epoch == 0 {
			t.Fatal(c.Snapshot())
		}
		c.CompleteAttempt(epoch, false, true, now)
		s := connectionSnapshot(c)
		if attempt == RetryLimit {
			if s.Phase != "waiting_network" || !s.Desired {
				t.Fatal(s)
			}
			break
		}
		if s.RetryAt-now != int64(RetrySeconds(attempt))*1000 || c.NextAttempt(s.RetryAt-1) != 0 {
			t.Fatal("unbounded or early retry", s)
		}
		now = s.RetryAt
	}
	c.ObserveUnderlay("b")
	epoch := c.NextAttempt(now)
	if epoch == 0 {
		t.Fatal("new OS network should reset recovery budget")
	}
	c.CompleteAttempt(epoch, false, false, now)
	if c.NextAttempt(now+100000) != 0 || connectionSnapshot(c).Phase != "failed" {
		t.Fatal("fatal error retried")
	}
	c.ObserveUnderlay("c")
	if c.NextAttempt(now+100000) != 0 {
		t.Fatal("new network retried terminal failure")
	}
	c.RequestConnection(false)
	c.RequestConnection(true)
	if c.NextAttempt(now) == 0 {
		t.Fatal("explicit retry should reset budget")
	}
}

func TestRetryAttemptRejectsPreviousCoreCallback(t *testing.T) {
	c := NewConnectionController()
	c.ObserveUnderlay("a")
	c.RequestConnection(true)
	first := c.NextAttempt(0)
	c.CompleteAttempt(first, false, true, 0)
	second := c.NextAttempt(2000)
	if second == first || second == 0 {
		t.Fatal("retry needs a distinct callback epoch")
	}
	c.CompleteAttempt(first, false, false, 2000)
	if connectionSnapshot(c).Phase != "connecting" {
		t.Fatal("old core killed retry")
	}
	c.CompleteAttempt(second, true, false, 2000)
	if connectionSnapshot(c).Phase != "connected" {
		t.Fatal(c.Snapshot())
	}
}

func TestTrafficInitialFailureWaitsForNetworkEvent(t *testing.T) {
	for _, event := range []string{"validation", "replacement", "loss and return", "stop"} {
		t.Run(event, func(t *testing.T) {
			c := NewConnectionController()
			c.ObserveUnderlay("wifi")
			c.RequestConnection(true)
			first := c.NextAttempt(0)
			c.FailTrafficAttempt(first, true, 0)
			c.ObserveUnderlay("wifi")
			if !c.WaitingForInitialNetwork() || c.RetryAfter(0) != -1 || c.NextAttempt(100000) != 0 {
				t.Fatal(c.Snapshot())
			}
			switch event {
			case "validation":
				c.NetworkBecameReachable()
			case "replacement":
				c.ObserveUnderlay("cellular")
			case "loss and return":
				c.ObserveUnderlay("")
				c.NetworkBecameReachable()
				if !c.WaitingForInitialNetwork() || c.NextAttempt(100001) != 0 {
					t.Fatal(c.Snapshot())
				}
				c.ObserveUnderlay("wifi")
			case "stop":
				c.RequestConnection(false)
				c.NetworkBecameReachable()
				c.ObserveUnderlay("cellular")
				if c.NextAttempt(100001) != 0 {
					t.Fatal(c.Snapshot())
				}
				return
			}
			second := c.NextAttempt(100001)
			if second <= first || c.NextAttempt(100001) != 0 {
				t.Fatal(c.Snapshot())
			}
			c.CompleteAttempt(first, true, false, 100001)
			c.FailTrafficAttempt(second, true, 100001)
			if !c.WaitingForInitialNetwork() {
				t.Fatal(c.Snapshot())
			}
		})
	}
}

func TestTrafficReconnectUsesBudgetUntilNewIntent(t *testing.T) {
	c := NewConnectionController()
	c.ObserveUnderlay("wifi")
	c.RequestConnection(true)
	c.CompleteAttempt(c.NextAttempt(0), true, false, 0)
	c.RestartConnected()
	c.FailTrafficAttempt(c.NextAttempt(1), true, 1)
	if c.RetryAfter(1) != 2000 || c.NextAttempt(2000) != 0 {
		t.Fatal(c.Snapshot())
	}
	c.FailTrafficAttempt(c.NextAttempt(2001), true, 2001)
	if c.RetryAfter(2001) != 5000 {
		t.Fatal(c.Snapshot())
	}
	c.ObserveUnderlay("cellular")
	c.FailTrafficAttempt(c.NextAttempt(2002), true, 2002)
	if c.RetryAfter(2002) != 2000 {
		t.Fatal(c.Snapshot())
	}
	c.RequestConnection(false)
	c.RequestConnection(true)
	c.FailTrafficAttempt(c.NextAttempt(2003), true, 2003)
	if !c.WaitingForInitialNetwork() {
		t.Fatal(c.Snapshot())
	}
}

func TestReachabilityOnSameNetwork(t *testing.T) {
	c := NewConnectionController()
	c.RequestConnection(true)
	c.ObserveUnderlay("wifi")
	first := c.NextAttempt(0)
	c.CompleteAttempt(first, false, true, 0)
	c.NetworkBecameReachable()
	retry := c.NextAttempt(1)
	if retry == 0 {
		t.Fatal("available path did not resume retry")
	}
	c.NetworkBecameReachable()
	c.CompleteAttempt(retry, true, false, 2)
	if connectionSnapshot(c).Phase != "connected" {
		t.Fatal("reachability replaced live attempt")
	}
	c.RequestConnection(false)
	c.NetworkBecameReachable()
	if c.NextAttempt(3) != 0 {
		t.Fatal("manual disconnect was undone")
	}
}
