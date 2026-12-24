package main

import (
	"io/fs"
	"runtime"
	"syscall"

	"golang.org/x/sys/windows"
)

// Junctions and other reparse points are never entered, whatever their mode.
func reparsePoint(fi fs.FileInfo) bool {
	d, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	return !ok || d.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// trayActive reports a tray of any XDial build in this session. A mutex
// that exists but cannot be opened also counts as running.
func trayActive() bool {
	h, e := windows.OpenMutex(windows.SYNCHRONIZE, false, wide(trayMutexName))
	if e == nil {
		windows.CloseHandle(h)
		return true
	}
	return e != windows.ERROR_FILE_NOT_FOUND
}

// removeOwnData serves the per-user installer, which runs as the user.
func removeOwnData() int {
	if trayActive() {
		return dataInUse
	}
	local, e := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_DONT_VERIFY)
	if e != nil || removeEditionData(local, editionFolder()) != nil {
		return dataKept
	}
	return 0
}

// removeDesktopData serves the elevated service uninstaller. It deletes the
// data of the desktop user, who must be the user the service was bound to
// (bound is empty when no service was registered). The removal runs while
// impersonating that user's shell token, so it can only delete what the user
// could delete, and Local AppData is resolved for that user, not for the
// administrator who confirmed the elevation.
func removeDesktopData(bound string) int {
	shell, _, _ := user32.NewProc("GetShellWindow").Call()
	if shell == 0 {
		return dataKept
	}
	var pid uint32
	windows.GetWindowThreadProcessId(windows.HWND(shell), &pid)
	h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return dataKept
	}
	defer windows.CloseHandle(h)
	var t windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE, &t) != nil {
		return dataKept
	}
	defer t.Close()
	u, e := t.GetTokenUser()
	if e != nil || u.User.Sid == nil || (bound != "" && u.User.Sid.String() != bound) {
		return dataKept
	}
	var user windows.Token
	if windows.DuplicateTokenEx(t, windows.TOKEN_QUERY|windows.TOKEN_IMPERSONATE, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &user) != nil {
		return dataKept
	}
	defer user.Close()
	local, e := user.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_DONT_VERIFY)
	if e != nil || asUser(user, func() error { return removeEditionData(local, editionFolder()) }) != nil {
		return dataKept
	}
	return 0
}

// asUser runs f on a dedicated thread that impersonates t. If the thread
// cannot revert, it stays locked and ends with its goroutine.
func asUser(t windows.Token, f func() error) error {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if e := windows.SetThreadToken(nil, t); e != nil {
			runtime.UnlockOSThread()
			done <- e
			return
		}
		err := f()
		if windows.RevertToSelf() != nil {
			done <- errDataRoot
			return
		}
		runtime.UnlockOSThread()
		done <- err
	}()
	return <-done
}
