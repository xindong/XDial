//go:build windows

package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestBrokerUpdateFrameRoundTrip(t *testing.T) {
	req := brokerUpdateRequest{
		Args: []string{"0.1.0", "1194", strings.Repeat("a", 40), "1234", strings.Repeat("b", 64), "213.1"},
	}
	frame, err := brokerUpdateFrame(req)
	if err != nil {
		t.Fatal(err)
	}
	got, marked := parseBrokerUpdateFrame(frame)
	if !marked || !reflect.DeepEqual(got, req) {
		t.Fatalf("round trip mismatch: marked=%v got=%#v want=%#v", marked, got, req)
	}
	if _, marked = parseBrokerUpdateFrame([]byte("not an update")); marked {
		t.Fatal("accepted a non-update frame")
	}
	if got, marked = parseBrokerUpdateFrame([]byte(brokerUpdatePrefix + "{")); !marked || len(got.Args) != 0 {
		t.Fatalf("malformed update frame was not rejected: marked=%v got=%#v", marked, got)
	}
}
