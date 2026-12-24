package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The service never opens a user-selected path. Only the installer bytes
// cross the pipe. The stage is a sibling of the fixed Program Files install
// (the installer checks that its own directory contains no extra files).
func updateStageDir() (string, error) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, brokerName()+".update"), nil
}

func createUpdateStage(dir string) error {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	return windows.CreateDirectory(wide(dir), &sa)
}

// Never recurse or follow a link. The replacement service starts before
// setup exits, so its first cleanup attempt can hit a sharing violation.
func removeUpdateStage(dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil {
		return os.IsNotExist(err)
	}
	if !plainDir(fi) {
		return false
	}
	p := filepath.Join(dir, "Setup.exe")
	if err = os.Remove(p); err != nil && !os.IsNotExist(err) {
		return false
	}
	return os.Remove(dir) == nil
}

func cleanPreviousStage(ctx context.Context) {
	dir, err := updateStageDir()
	if err != nil || removeUpdateStage(dir) {
		return
	}
	go func() {
		for i := 0; i < 120; i++ {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			if removeUpdateStage(dir) {
				return
			}
		}
	}()
}

// Read the authenticated installer's version resource, including the full
// build number (the numeric PE field itself is limited to 16 bits).
func signedInstallerMatches(path string, rel updateRelease) bool {
	n, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil || n == 0 || n > 1<<20 {
		return false
	}
	buf := make([]byte, n)
	block := unsafe.Pointer(&buf[0])
	if windows.GetFileVersionInfo(path, 0, n, block) != nil {
		return false
	}
	var pair *[2]uint16
	var size uint32
	if windows.VerQueryValue(block, "\\VarFileInfo\\Translation", unsafe.Pointer(&pair), &size) != nil || pair == nil || size < 4 {
		return false
	}
	prefix := fmt.Sprintf("\\StringFileInfo\\%04x%04x\\", pair[0], pair[1])
	read := func(key string) string {
		var data *uint16
		var length uint32
		if windows.VerQueryValue(block, prefix+key, unsafe.Pointer(&data), &length) != nil || data == nil || length == 0 || length > 512 {
			return ""
		}
		return windows.UTF16ToString(unsafe.Slice(data, length))
	}
	return installerIdentity(rel, read("ProductName"), read("FileVersion"), read("ProductVersion"), read("XDialUpdate"))
}

const updateResultKey = "Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\XDialWintunEmployee"

func stageBrokerUpdate(ctx context.Context, c net.Conn, req brokerUpdateRequest) error {
	current, ok := runningVersion()
	base, enabled := feedBase(updateBase)
	if !ok || !enabled || employeeProfile == "" || trayBuild != "1" || !installedHome() || runtime.GOARCH != "amd64" {
		return errLease
	}
	rel, ok := updateArguments(req.Args, current)
	if !ok {
		return errLease
	}
	lookup, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	published, err := fetchUpdate(lookup, base)
	if err != nil || !approvedRelease(current, rel, published) {
		return errLease
	}
	dir, err := updateStageDir()
	if err != nil || createUpdateStage(dir) != nil {
		return errLease
	}
	started := false
	defer func() {
		if !started {
			removeUpdateStage(dir)
		}
	}()
	path := filepath.Join(dir, "Setup.exe")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err = sendFrame(c, []byte{2}); err == nil {
		_, err = io.CopyN(f, c, rel.size)
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return errLease
	}
	lock, err := lockUpdateFile(path)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(lock)
	if verifyInstaller(path, published) != nil || !signedInstallerMatches(path, published) || ctx.Err() != nil {
		return errLease
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, updateResultKey, registry.SET_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return err
	}
	err = k.SetStringValue("UpdateResult", "pending")
	k.Close()
	if err != nil {
		return err
	}
	cmd := exec.Command(path, "/S", "/UPDATEONLY", "/FULLCODE")
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err = cmd.Start(); err != nil {
		return err
	}
	started = true
	// If setup exits before stopping this service, no replacement service
	// will be around to reclaim the stage.
	go func() { cmd.Wait(); removeUpdateStage(dir) }()
	return nil
}
