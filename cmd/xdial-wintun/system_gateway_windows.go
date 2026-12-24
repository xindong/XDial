package main

import (
	"crypto/sha256"
	"encoding/binary"
	"unsafe"

	"golang.org/x/sys/windows"
)

var openGatewayMapping = windows.NewLazySystemDLL("kernel32.dll").NewProc("OpenFileMappingW")
var copyGatewayBytes = windows.NewLazySystemDLL("kernel32.dll").NewProc("RtlMoveMemory")

// The tray owns one session-local, page-file-backed section until the worker
// acknowledges the copy or exits. Reject any pre-existing object. No gateway
// name is placed in the command line, object name or environment.
func (s *traySession) offerGateway(id, server string) error {
	record, err := encodeGateway(server)
	if err != nil || s.gateway != 0 || len(s.resources) > maxPreparedBytes {
		return errChanged
	}
	b := binary.LittleEndian.AppendUint32(record[:], uint32(len(s.resources)))
	b = append(b, s.resources...)
	h, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE, 0, uint32(len(b)), eventKey(id, "gateway"))
	if err != nil {
		if h != 0 {
			windows.CloseHandle(h)
		}
		return errChanged
	}
	view, err := windows.MapViewOfFile(h, windows.FILE_MAP_WRITE, 0, 0, uintptr(len(b)))
	if err != nil {
		windows.CloseHandle(h)
		return errChanged
	}
	copyGatewayBytes.Call(view, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	if windows.UnmapViewOfFile(view) != nil {
		windows.CloseHandle(h)
		return errChanged
	}
	s.gateway = h
	return nil
}

func (s *traySession) releaseGateway() {
	if s.gateway != 0 {
		windows.CloseHandle(s.gateway)
		s.gateway = 0
	}
}

func readGateway(id string) (string, error) {
	var s traySession
	return s.readOffer(id)
}
func (s *traySession) readOffer(id string) (string, error) {
	var b gatewayRecord
	h, _, _ := openGatewayMapping.Call(windows.FILE_MAP_READ, 0, uintptr(unsafe.Pointer(eventKey(id, "gateway"))))
	if h == 0 {
		return "", errChanged
	}
	defer windows.CloseHandle(windows.Handle(h))
	const header = uintptr(len(gatewayRecord{}) + 4)
	view, err := windows.MapViewOfFile(windows.Handle(h), windows.FILE_MAP_READ, 0, 0, header)
	if err != nil {
		return "", errChanged
	}
	var size [4]byte
	copyGatewayBytes.Call(uintptr(unsafe.Pointer(&b[0])), view, uintptr(len(b)))
	copyGatewayBytes.Call(uintptr(unsafe.Pointer(&size[0])), view+uintptr(len(b)), 4)
	if windows.UnmapViewOfFile(view) != nil {
		return "", errChanged
	}
	n := binary.LittleEndian.Uint32(size[:])
	if n > maxPreparedBytes {
		return "", errChanged
	}
	if n != 0 {
		view, err = windows.MapViewOfFile(windows.Handle(h), windows.FILE_MAP_READ, 0, 0, uintptr(n)+header)
		if err != nil {
			return "", errChanged
		}
		buf := make([]byte, n)
		copyGatewayBytes.Call(uintptr(unsafe.Pointer(&buf[0])), view+header, uintptr(n))
		if windows.UnmapViewOfFile(view) != nil {
			return "", errChanged
		}
		s.resources = string(buf)
	}
	return b.decode()
}

func (s *traySession) systemArgs(id, server string) (string, error) {
	mode := "-system-worker"
	if server != "" {
		if err := s.offerGateway(id, server); err != nil {
			return "", err
		}
		mode = "-system-line-worker"
	}
	return windows.ComposeCommandLine([]string{mode, id}), nil
}

// The same-user, same-image parent check precedes this read. Binding the
// event names to the copy rejects changed bytes before showing the form.
func (s *traySession) acceptGateway(id string, selected bool) (string, error) {
	var server string
	if selected {
		var err error
		server, err = s.readOffer(id)
		if err != nil {
			return "", errCancelled
		}
	}
	if s.openSignals(s.dialKey(id, server)) != nil || windows.SetEvent(s.verified) != nil {
		return "", errCancelled
	}
	return server, nil
}

// Bind the resource bytes to the same random session and reviewed request
// as the signals. A missing, modified or truncated offer cannot be accepted.
func (s *traySession) dialKey(id, server string) string {
	if len(s.resources) > 0 {
		sum := sha256.Sum256([]byte(s.resources))
		server += "\x00" + string(sum[:])
	}
	return systemSignalID(id, server)
}
