package main

import (
	"errors"
	"os/exec"
	"path/filepath"

	"golang.org/x/sys/windows"
)

const (
	updateInvalid  = 50
	updateReported = 51
)

// Keep the executable read-only and deny replacement from verification until
// setup has exited. Neither the installer path nor the restart path is a flag.
func lockUpdateFile(path string) (windows.Handle, error) {
	return windows.CreateFile(wide(path), windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
}

func applyUpdate(args []string) int {
	if employeeProfile == "" || installedHome() {
		return updateInvalid
	}
	current, ok := runningVersion()
	if !ok {
		return updateInvalid
	}
	rel, ok := updateArguments(args, current)
	if !ok {
		return updateInvalid
	}
	dir, err := updateDir()
	image, ok := installedImage()
	if err != nil || !ok {
		return updateInvalid
	}
	facts := readInstallFacts(filepath.Dir(image))
	if !matchesInstallation(facts, current, runningRevision()) {
		return updateInvalid
	}
	path := filepath.Join(dir, rel.fileName())
	lock, err := lockUpdateFile(path)
	if err != nil {
		return updateInvalid
	}
	defer windows.CloseHandle(lock)
	if verifyInstaller(path, rel) != nil {
		return updateInvalid
	}
	applyUIPreferences()
	if err = requestBrokerUpdate(path, rel); err != nil {
		showError(errors.New(tr("服务未确认更新请求，请检查网络和版本后重试。", "The service did not acknowledge the update. Check your network and version.")))
		return updateReported
	}
	if err = waitBrokerUpdate(image, rel); err != nil {
		showError(err)
		return updateReported
	}
	cmd := exec.Command(image)
	cmd.Dir = filepath.Dir(image)
	if cmd.Start() != nil {
		showError(errors.New(tr("已完成更新，请从开始菜单重新打开 XDial。", "Update installed. Reopen XDial from Start.")))
		return updateReported
	}
	cmd.Process.Release()
	return 0
}
