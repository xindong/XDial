package main

import (
	"strings"
	"testing"
)

func TestServiceReleasePolicy(t *testing.T) {
	current := appVersion{name: "0.1.0", build: 1000344}
	v := appVersion{name: "0.1.0", build: 1000345, display: "210.1"}
	published := updateRelease{version: v, revision: strings.Repeat("a", 40), sha256: strings.Repeat("b", 64), size: 12345}
	if !approvedRelease(current, published, published) || approvedRelease(v, published, published) {
		t.Fatal("wrong version ordering")
	}
	for _, mutate := range []func(*updateRelease){func(r *updateRelease) { r.version.build++ }, func(r *updateRelease) { r.version.display = "" }, func(r *updateRelease) { r.size++ }, func(r *updateRelease) { r.sha256 = strings.Repeat("a", 64) }, func(r *updateRelease) { r.revision = strings.Repeat("b", 40) }} {
		bad := published
		mutate(&bad)
		if approvedRelease(current, bad, published) {
			t.Fatal("accepted mismatched request")
		}
	}
	marker := "xdial-windows-employee/amd64/" + published.revision
	if !installerIdentity(published, "XDial", v.dotted(), v.label(), marker) {
		t.Fatal("wrong identity")
	}
	for _, bad := range []string{"", strings.Replace(marker, "employee", "public", 1), strings.Replace(marker, "amd64", "arm64", 1), marker[:len(marker)-1] + "c"} {
		if installerIdentity(published, "XDial", v.dotted(), v.label(), bad) {
			t.Fatal("accepted wrong package")
		}
	}
	if installerIdentity(published, "XDial", current.dotted(), v.label(), marker) || installerIdentity(published, "Other", v.dotted(), v.label(), marker) {
		t.Fatal("accepted wrong product/version")
	}
}
