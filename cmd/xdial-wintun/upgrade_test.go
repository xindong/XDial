package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

const upgradeRoot = `C:\Program Files\XDialWintunEmployee`

func upgradeFixture() installFacts {
	return installFacts{
		location:  upgradeRoot,
		uninstall: `"` + upgradeRoot + `\Uninstall.exe"`,
		name:      "XDial 员工版 Employee-5c3b8db 网卡服务版",
		version:   "Employee-5c3b8db",
		entries:   []string{"Uninstall.exe", "xdial-wintun-tray.exe"},
	}
}

func TestUpgradeAllowed(t *testing.T) {
	if !upgradeAllowed(upgradeFixture(), "Employee", "员工版", upgradeRoot) {
		t.Fatal("rejected this edition's installation")
	}
	// Leftovers of an interrupted upgrade and a case-folded path are accepted.
	f := upgradeFixture()
	f.location = `c:\program files\xdialwintunemployee`
	f.entries = append(f.entries, "xdial-wintun-tray.exe.upgrade-old", "Uninstall.exe.upgrade-old")
	if !upgradeAllowed(f, "Employee", "员工版", upgradeRoot) {
		t.Fatal("rejected interrupted upgrade")
	}
	for name, change := range map[string]func(*installFacts){
		"other location":    func(f *installFacts) { f.location = `D:\XDialWintunEmployee` },
		"no location":       func(f *installFacts) { f.location = "" },
		"other uninstaller": func(f *installFacts) { f.uninstall = `"` + upgradeRoot + `\other.exe"` },
		"other edition": func(f *installFacts) {
			f.version, f.name = "Public-5c3b8db", "XDial 员工版 Public-5c3b8db 网卡服务版"
		},
		"renamed": func(f *installFacts) { f.name = "XDial 公版 Employee-5c3b8db 网卡服务版" },
		"long revision": func(f *installFacts) {
			f.version, f.name = "Employee-5c3b8db0", "XDial 员工版 Employee-5c3b8db0 网卡服务版"
		},
		"path revision": func(f *installFacts) {
			f.version, f.name = `Employee-..\abcd`, `XDial 员工版 Employee-..\abcd 网卡服务版`
		},
		"foreign file": func(f *installFacts) { f.entries = append(f.entries, "notes.txt") },
		"subdirectory": func(f *installFacts) { f.entries = append(f.entries, `data\`) },
		"directory named like the image": func(f *installFacts) {
			f.entries = []string{"Uninstall.exe", `xdial-wintun-tray.exe\`}
		},
		"missing image":       func(f *installFacts) { f.entries = []string{"Uninstall.exe"} },
		"missing uninstaller": func(f *installFacts) { f.entries = []string{"xdial-wintun-tray.exe"} },
		"no registration":     func(f *installFacts) { *f = installFacts{entries: f.entries} },
	} {
		f := upgradeFixture()
		change(&f)
		if upgradeAllowed(f, "Employee", "员工版", upgradeRoot) {
			t.Error("accepted", name)
		}
	}
	// The same revision and any other revision of the edition are accepted.
	f = upgradeFixture()
	f.version, f.name = "Employee-0000000", "XDial 员工版 Employee-0000000 网卡服务版"
	if !upgradeAllowed(f, "Employee", "员工版", upgradeRoot) {
		t.Fatal("rejected another revision")
	}
	// Current registrations: a real version, the commit kept in XDialBuild.
	f = upgradeFixture()
	f.name, f.version, f.build = "XDial 员工版 网卡服务版", "0.1.0.1187", "Employee-5c3b8db"
	if !upgradeAllowed(f, "Employee", "员工版", upgradeRoot) {
		t.Fatal("rejected a versioned installation")
	}
	f.name = "XDial"
	if !upgradeAllowed(f, "Employee", "员工版", upgradeRoot) {
		t.Fatal("rejected XDial on a subsequent upgrade")
	}
	for name, change := range map[string]func(*installFacts){
		"arbitrary name":  func(f *installFacts) { f.name = "Other" },
		"commit in name":  func(f *installFacts) { f.name = "XDial 员工版 Employee-5c3b8db 网卡服务版" },
		"other edition":   func(f *installFacts) { f.build = "Public-5c3b8db" },
		"bad build":       func(f *installFacts) { f.build = "Employee-..\\abc" },
		"three parts":     func(f *installFacts) { f.version = "0.1.0" },
		"text version":    func(f *installFacts) { f.version = "Employee-5c3b8db" },
		"oversize number": func(f *installFacts) { f.version = "0.1.0.2100000001" },
	} {
		g := f
		change(&g)
		if upgradeAllowed(g, "Employee", "员工版", upgradeRoot) {
			t.Error("accepted", name)
		}
	}
	public := `C:\Program Files\XDialWintunPublic`
	f = installFacts{location: public, uninstall: `"` + public + `\Uninstall.exe"`, name: "XDial 公版 Public-5c3b8db 网卡服务版", version: "Public-5c3b8db", entries: []string{"xdial-wintun-tray.exe", "Uninstall.exe"}}
	if !upgradeAllowed(f, "Public", "公版", public) || upgradeAllowed(f, "Employee", "员工版", upgradeRoot) {
		t.Fatal("edition separation")
	}
}

func TestBoundSID(t *testing.T) {
	prefix := `"` + upgradeRoot + `\xdial-wintun-tray.exe" -adapter-service `
	if sid, ok := boundSID(prefix+"S-1-5-21-1-2-3-1001", prefix); !ok || sid != "S-1-5-21-1-2-3-1001" {
		t.Fatal("rejected registered service", sid)
	}
	for _, bad := range []string{
		prefix,
		prefix + "S-1-5-21-1 -extra",
		prefix + `"S-1-5-21-1"`,
		`"C:\Other\xdial-wintun-tray.exe" -adapter-service S-1-5-21-1`,
		`"` + upgradeRoot + `\xdial-wintun-tray.exe" -login S-1-5-21-1`,
	} {
		if _, ok := boundSID(bad, prefix); ok {
			t.Error("accepted", bad)
		}
	}
}

func TestUpgradeTargets(t *testing.T) {
	image := upgradeRoot + `\xdial-wintun-tray.exe`
	procs := []imageProcess{
		{pid: 10, parent: 4, image: image},                              // service
		{pid: 20, parent: 3, image: image},                              // tray
		{pid: 21, parent: 20, image: image},                             // its worker
		{pid: 30, parent: 3, image: `C:\Users\u\xdial-wintun-tray.exe`}, // portable copy
		{pid: 31, parent: 30, image: image},                             // started by the portable copy
		{pid: 40, parent: 3, image: `c:\program files\xdialwintunemployee\XDIAL-WINTUN-TRAY.EXE`},
	}
	roots, all := upgradeTargets(procs, image, 10)
	if !slices.Equal(roots, []uint32{20, 31, 40}) || !slices.Equal(all, []uint32{20, 21, 31, 40}) {
		t.Fatal(roots, all)
	}
	// After the service stops nothing of the image may remain.
	if _, all = upgradeTargets(procs[:1], image, 0); !slices.Equal(all, []uint32{10}) {
		t.Fatal(all)
	}
}

// The installer and the helper must agree on exit codes, backup names and
// the image they replace.
func TestUpgradeInstallerContract(t *testing.T) {
	b, e := os.ReadFile("installer/service.nsi")
	if e != nil {
		t.Fatal(e)
	}
	nsi := string(b)
	if strings.Contains(nsi, "网卡服务版") {
		t.Fatal("legacy display name in the installer")
	}
	for _, want := range []string{
		`!define APP "XDial"`,
		`!define GUI "` + installedGUI + `"`,
		`-upgrade-adapter stop' $0`,
		`-upgrade-adapter start' $0`,
		fmt.Sprintf("StrCmp $0 %d collision", upgradeRefused),
		fmt.Sprintf("StrCmp $0 %d upgrade_kept upgrade_broken", upgradeRestored),
		`"$INSTDIR\${GUI}` + upgradeBackup + `"`,
		`"$INSTDIR\` + installedUninstall + upgradeBackup + `"`,
		`'$\"$INSTDIR\` + installedUninstall + `$\"'`,
	} {
		if !strings.Contains(nsi, want) {
			t.Error("installer lacks", want)
		}
	}
	// The service is never deleted or recreated during an upgrade.
	upgrade := nsi[strings.Index(nsi, " upgrade:"):strings.Index(nsi, "Section \"-Uninstall\"")]
	if strings.Contains(upgrade, "-remove-adapter") || strings.Contains(upgrade, "-install-adapter") || strings.Contains(upgrade, "DeleteRegKey") {
		t.Fatal("upgrade path re-registers the service or drops the registration")
	}
}

func TestDesktopShortcutContract(t *testing.T) {
	data, err := os.ReadFile("installer/service.nsi")
	if err != nil {
		t.Fatal(err)
	}
	setup, uninstall, ok := strings.Cut(strings.ReplaceAll(string(data), "\r\n", "\n"), "Section \"-Uninstall\"")
	if !ok {
		t.Fatal("missing uninstall section")
	}
	for _, want := range []string{
		"!define DESKTOP_LINK \"$DESKTOP\\${APP}.lnk\"",
		"StrCmp $InstallResult 0 done failed", "Goto done",
		"IfFileExists \"${DESKTOP_LINK}\" desktop_done",
		"CopyFileW(w \"${SHORTCUT}\", w \"${DESKTOP_LINK}\", i 1)",
		"WriteRegStr HKLM \"${KEY}\" \"DesktopShortcutTime\" \"$0:$1\"",
	} {
		if !strings.Contains(setup, want) {
			t.Error("missing shortcut setup", want)
		}
	}
	if strings.Index(setup, "kernel32::CopyFileW(w \"${SHORTCUT}\"") < strings.Index(setup, "\n done:") {
		t.Fatal("desktop shortcut created before successful setup")
	}
	for _, want := range []string{"ReadRegStr $0 HKLM \"${KEY}\" \"DesktopShortcutTime\"", "GetFileTime \"${DESKTOP_LINK}\" $3 $4", "StrCmp $0 \"$3:$4\" 0 desktop_kept\n Delete \"${DESKTOP_LINK}\""} {
		if !strings.Contains(uninstall, want) {
			t.Error("missing shortcut uninstall guard", want)
		}
	}
}
