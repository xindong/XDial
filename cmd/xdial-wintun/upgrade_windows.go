package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc/mgr"
)

// upgradeAdapter runs from the new payload, which the elevated installer
// stages outside the installation directory. "stop" verifies the existing
// installation, ends its trays and stops the service so the image can be
// replaced. "start" refreshes the service description and starts whatever
// image is installed. Both keep the registered path and bound desktop user.
func upgradeAdapter(phase string) int {
	image, ok := installedImage()
	// The installer runs this command from its signed staging directory. The
	// executable therefore cannot satisfy installedHome, which is reserved for
	// the tray and the long-running service image. Trust the fixed installation
	// path and the service binding below instead.
	if !ok || !windows.GetCurrentProcessToken().IsElevated() || (phase != "stop" && phase != "start") {
		return upgradeRefused
	}
	m, e := mgr.Connect()
	if e != nil {
		return upgradeRefused
	}
	defer m.Disconnect()
	s, e := m.OpenService(brokerName())
	if e != nil {
		return upgradeRefused
	}
	defer s.Close()
	if !ownBroker(s, image) {
		return upgradeRefused
	}
	if phase == "start" {
		cfg, e := s.Config()
		if e != nil {
			return upgradeBroken
		}
		cfg.DisplayName, cfg.Description, cfg.StartType = brokerDisplay(), brokerDescription, mgr.StartAutomatic
		if s.UpdateConfig(cfg) != nil || !startBroker(s) {
			return upgradeBroken
		}
		return 0
	}
	mode := strings.TrimPrefix(brokerName(), "XDialWintun")
	if !upgradeAllowed(readInstallFacts(filepath.Dir(image)), mode, editionName(), filepath.Dir(image)) {
		return upgradeRefused
	}
	if releaseImage(s, image) {
		return 0
	}
	// Leave the previous version running.
	if startBroker(s) {
		return upgradeRestored
	}
	return upgradeBroken
}

func readInstallFacts(root string) installFacts {
	var f installFacts
	k, e := registry.OpenKey(registry.LOCAL_MACHINE, `Software\Microsoft\Windows\CurrentVersion\Uninstall\`+brokerName(), registry.QUERY_VALUE|registry.WOW64_64KEY)
	if e != nil {
		return f
	}
	defer k.Close()
	f.location, _, _ = k.GetStringValue("InstallLocation")
	f.uninstall, _, _ = k.GetStringValue("UninstallString")
	f.name, _, _ = k.GetStringValue("DisplayName")
	f.version, _, _ = k.GetStringValue("DisplayVersion")
	f.build, _, _ = k.GetStringValue("XDialBuild")
	entries, e := os.ReadDir(root)
	if e != nil {
		return installFacts{}
	}
	for _, d := range entries {
		name := d.Name()
		if !d.Type().IsRegular() {
			name += `\`
		}
		f.entries = append(f.entries, name)
	}
	return f
}

// releaseImage ends every process of the installed image. Trays go first.
// Their workers see the parent exit and withdraw the session through the
// running service. The service stops last, like uninstallation.
func releaseImage(s *mgr.Service, image string) bool {
	enableDebugPrivilege()
	st, e := s.Query()
	if e != nil {
		return false
	}
	roots, _ := upgradeTargets(imageProcesses(image), image, st.ProcessId)
	for _, pid := range roots {
		endImage(pid, image)
	}
	if !waitImage(image, st.ProcessId, 20*time.Second) {
		_, rest := upgradeTargets(imageProcesses(image), image, st.ProcessId)
		for _, pid := range rest {
			endImage(pid, image)
		}
		if !waitImage(image, st.ProcessId, 5*time.Second) {
			return false
		}
	}
	return stopBroker(s) && waitImage(image, 0, 10*time.Second)
}

func waitImage(image string, service uint32, d time.Duration) bool {
	for until := time.Now().Add(d); ; time.Sleep(150 * time.Millisecond) {
		if _, all := upgradeTargets(imageProcesses(image), image, service); len(all) == 0 {
			return true
		}
		if time.Now().After(until) {
			return false
		}
	}
}

func imageProcesses(image string) []imageProcess {
	snap, e := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if e != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	var out []imageProcess
	var p windows.ProcessEntry32
	p.Size = uint32(unsafe.Sizeof(p))
	for e = windows.Process32First(snap, &p); e == nil; e = windows.Process32Next(snap, &p) {
		if !strings.EqualFold(windows.UTF16ToString(p.ExeFile[:]), filepath.Base(image)) {
			continue
		}
		// Portable copies share the file name. Match the full image path.
		if path := processImage(p.ProcessID); path != "" {
			out = append(out, imageProcess{pid: p.ProcessID, parent: p.ParentProcessID, image: path})
		}
	}
	return out
}

func processImage(pid uint32) string {
	h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	return handleImage(h)
}

func handleImage(h windows.Handle) string {
	buf := make([]uint16, 32768)
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

// Recheck the image on the opened handle so a reused PID is never ended.
func endImage(pid uint32, image string) {
	h, e := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if e != nil {
		return
	}
	defer windows.CloseHandle(h)
	if strings.EqualFold(handleImage(h), image) && windows.TerminateProcess(h, exitCancelled) == nil {
		windows.WaitForSingleObject(h, 5000)
	}
}

// Trays of other desktop users are only accessible with this privilege.
func enableDebugPrivilege() {
	var t windows.Token
	if windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &t) != nil {
		return
	}
	defer t.Close()
	var p windows.Tokenprivileges
	if windows.LookupPrivilegeValue(nil, wide("SeDebugPrivilege"), &p.Privileges[0].Luid) != nil {
		return
	}
	p.PrivilegeCount = 1
	p.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	windows.AdjustTokenPrivileges(t, false, &p, 0, nil, nil)
}
