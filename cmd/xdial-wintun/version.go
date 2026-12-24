package main

import (
	"strconv"
	"strings"
)

// Stamped at link time from a clean checkout. Never infer the running version
// from a shortcut, installation directory or configuration library.
var buildRevision string

// Stamped by the packager with buildRevision. The name follows the Android
// versionName; the build number alone orders updates, like versionCode.
var buildVersion, buildNumber, buildDisplay string

type appVersion struct {
	name    string // three numeric parts, such as 0.1.0
	build   int
	display string // server-supplied tag build and release serial, e.g. 210.1
}

// The display name uses three WORDs. The build code has Android's full
// range and is independent of the fixed-width PE file version.
const maxVersionCode = 2_100_000_000

func parseAppVersion(name, build string) (appVersion, bool) {
	parts := strings.Split(name, ".")
	if len(parts) != 3 {
		return appVersion{}, false
	}
	for _, p := range parts {
		if !versionPart(p) {
			return appVersion{}, false
		}
	}
	n, err := strconv.Atoi(build)
	if err != nil || n < 1 || n > maxVersionCode || strconv.Itoa(n) != build {
		return appVersion{}, false
	}
	return appVersion{name: name, build: n}, true
}

func versionPart(p string) bool {
	if p == "" || len(p) > 5 || (len(p) > 1 && p[0] == '0') {
		return false
	}
	for _, c := range p {
		if c < '0' || c > '9' {
			return false
		}
	}
	n, _ := strconv.Atoi(p)
	return n <= 65535
}

func validDisplay(s string) bool {
	base, serial, ok := strings.Cut(s, ".")
	if !ok {
		return false
	}
	for _, part := range []string{base, serial} {
		n, err := strconv.ParseInt(part, 10, 32)
		if err != nil || n < 1 || strconv.FormatInt(n, 10) != part {
			return false
		}
	}
	return true
}

func (v appVersion) label() string {
	display := v.display
	if display == "" {
		display = strconv.Itoa(v.build)
	}
	return v.name + " (" + display + ")"
}

// Cache names and the file version string use the monotonic update code.
func (v appVersion) dotted() string { return v.name + "." + strconv.Itoa(v.build) }

// wireClientVersion is the versionName sent to ocserv. Keep the Windows UA
// aligned with Android. The monotonic build code remains an update concern.
func wireClientVersion() string {
	v, ok := runningVersion()
	if !ok {
		return ""
	}
	return v.name
}

// runningVersion is only trusted next to a valid revision.
func runningVersion() (appVersion, bool) {
	if runningRevision() == "unknown" {
		return appVersion{}, false
	}
	v, ok := parseAppVersion(buildVersion, buildNumber)
	v.display = buildDisplay
	return v, ok && (v.display == "" || validDisplay(v.display))
}

func runningRevision() string {
	if len(buildRevision) != 40 {
		return "unknown"
	}
	for _, c := range buildRevision {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "unknown"
		}
	}
	return buildRevision
}

func panelVersion() string {
	rev := runningRevision()
	if rev == "unknown" {
		return "测试版 · 未标版本"
	}
	if v, ok := runningVersion(); ok {
		return v.label() + " · " + rev[:7]
	}
	return "测试版 · " + rev[:7]
}

// settingsVersion is the 关于与更新 value: the version alone when stamped.
func settingsVersion() string {
	if v, ok := runningVersion(); ok {
		return v.label()
	}
	return panelVersion()
}

func diagnosticVersion() string {
	rev := runningRevision()
	if rev == "unknown" {
		return "XDial · 未标版本"
	}
	if v, ok := runningVersion(); ok {
		return "XDial · " + v.label() + " · " + rev
	}
	return "XDial · " + rev
}
