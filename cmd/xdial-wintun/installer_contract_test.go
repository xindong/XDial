package main

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestServiceInstallerRequiresElevationAndOffersRetry(t *testing.T) {
	b, err := os.ReadFile("installer/service.nsi")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		"RequestExecutionLevel admin",
		"shell32::IsUserAnAdmin()",
		"-install-adapter",
		"StrCmp $InstallResult " + strconv.Itoa(installOwnerRefused) + " owner_refused",
		"请登录原安装账户",
		"以管理员身份运行",
		"UAC",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("service installer missing %q", want)
		}
	}
}

func TestInAppUpdateUsesInstalledService(t *testing.T) {
	b, err := os.ReadFile("update_install_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		"requestBrokerUpdate(path, rel)",
		"waitBrokerUpdate(image, rel)",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("in-app update missing %q", want)
		}
	}
	for _, forbidden := range []string{
		"ShellExecuteExW",
		"runas",
		"silentSetup",
	} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("in-app update still contains %q", forbidden)
		}
	}
}

func TestInterruptedInstallDesktopOwner(t *testing.T) {
	const desktop, admin = "S-1-5-21-1-2-3-1001", "S-1-5-21-1-2-3-1002"
	const shellPID = 123
	identity := func(pid uint32, sameImage, allowElevated bool) (string, error) {
		if sameImage || !allowElevated {
			t.Fatal("elevated Explorer must qualify")
		}
		if pid == shellPID {
			return desktop, nil
		}
		return admin, nil
	}
	sid, err := installDesktopUser(shellPID, identity)
	if err != nil || sid != desktop || !canRecoverBroker(sid, desktop, true) {
		t.Fatal("same desktop cannot recover after administrator elevation", err)
	}
	if canRecoverBroker(sid, admin, true) || canRecoverBroker(sid, desktop, false) || canRecoverBroker("", "", true) {
		t.Fatal("different or unverified service accepted")
	}
	if _, err := installDesktopUser(0, identity); err != errInstallOwner {
		t.Fatal("missing shell accepted")
	}
	if _, err := installDesktopUser(shellPID, func(uint32, bool, bool) (string, error) {
		return desktop, os.ErrPermission
	}); err != errInstallOwner {
		t.Fatal("unreadable token accepted")
	}
}
