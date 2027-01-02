//go:build harmony && arm64

package main

/*
#include <stdlib.h>
#include <net/if.h>
#include <sys/ioctl.h>
#include <sys/socket.h>
#include <string.h>
#include <unistd.h>

static unsigned int linkInfo(const char *name, unsigned int *flags) {
    struct ifreq req = {0};
    if (!name[0] || strlen(name) >= IFNAMSIZ) return 0;
    strcpy(req.ifr_name, name);
    int fd = socket(AF_INET, SOCK_DGRAM | SOCK_CLOEXEC, 0);
    if (fd < 0) return 0;
    unsigned int index = if_nametoindex(name);
#ifdef SIOCGIFINDEX
    if (!index && ioctl(fd, SIOCGIFINDEX, &req) == 0) index = req.ifr_ifindex;
#endif
    if (ioctl(fd, SIOCGIFFLAGS, &req) == 0) *flags = req.ifr_flags;
    else index = 0;
    close(fd);
    return index;
}
*/
import "C"

import (
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"unsafe"

	"github.com/kafeifei/xdial/core/libbox"
)

type harmonyCoreCallback struct {
	handle uint32
}

func (c *harmonyCoreCallback) OnStatusChanged(statusJSON string) {
	if !strings.Contains(statusJSON, `"status":"disconnected"`) {
		return
	}
	registry.Lock()
	r := runs[c.handle]
	registry.Unlock()
	if r != nil && !r.stopExpected.Load() {
		r.intent.RequestConnection(false)
	}
}

func (c *harmonyCoreCallback) OnError(_ int, _ string) {}

var registry = struct {
	sync.Mutex
	next  uint32
	cores map[uint32]*libbox.Libbox
}{cores: make(map[uint32]*libbox.Libbox)}

//export XDialCreate
func XDialCreate(version, systemVersion, deviceType *C.char) C.uint {
	return createCore(C.GoString(version), C.GoString(systemVersion), C.GoString(deviceType))
}

func createCore(version, systemVersion, deviceType string) C.uint {
	libbox.SetClientIdentity(version, "OpenHarmony", systemVersion, deviceType)
	return newHandle()
}

func newHandle() C.uint {
	registry.Lock()
	defer registry.Unlock()
	for {
		registry.next++
		id := registry.next
		if id != 0 && registry.cores[id] == nil {
			registry.cores[id] = libbox.New(&harmonyCoreCallback{handle: id})
			return C.uint(id)
		}
	}
}

func result(err error) *C.char {
	if err != nil {
		return C.CString(err.Error())
	}
	return nil
}

// releaseHandle removes a handle and stops its core. It returns only after an
// in-flight transaction on the handle has finished with the core, so the
// caller may then destroy the system TUN.
func releaseHandle(id uint32) error {
	registry.Lock()
	core := registry.cores[id]
	done := inflight[id]
	delete(registry.cores, id)
	delete(pending, id)
	delete(links, id)
	r := runs[id]
	delete(runs, id)
	registry.Unlock()
	if r != nil && !r.stopExpected.Load() {
		r.intent.RequestConnection(false)
	}
	if core == nil {
		return errors.New("invalid core handle")
	}
	// Stop cancels a start the core has already entered. A call that has not
	// reached the core yet finds the handle gone and stops the core itself.
	err := core.Stop()
	if done != nil {
		<-done
	}
	return err
}

// XDialRelease releases a handle. Stop can wait for an in-flight start, so it
// is called from a Node-API worker thread.
//
//export XDialRelease
func XDialRelease(handle C.uint) *C.char {
	return result(releaseHandle(uint32(handle)))
}

type snapshot struct {
	NetID     underlay `json:"netId"`
	DNS       []string `json:"dns"`
	Validated bool     `json:"validated"`
	Name      string   `json:"name"`
	Index     uint32   `json:"index"`
	Type      string   `json:"type"`
	Facts     struct {
		MTU       int      `json:"mtu"`
		Addresses []string `json:"addresses"`
		Flags     uint32   `json:"flags"`
	} `json:"facts"`
}

//export XDialNetwork
func XDialNetwork(handle C.uint, raw *C.char, index *C.uint) *C.char {
	registry.Lock()
	defer registry.Unlock()
	core := registry.cores[uint32(handle)]
	if core == nil {
		return result(errors.New("invalid core handle"))
	}
	if raw == nil || index == nil {
		return result(errors.New("missing network snapshot"))
	}
	if inflight[uint32(handle)] != nil {
		return result(errors.New("VPN handle busy"))
	}
	*index = 0
	if *raw == 0 {
		delete(links, uint32(handle))
		core.SetDefaultInterface("", 0)
		return result(core.SetNetworkInterfaces("[]"))
	}
	var s snapshot
	if err := json.Unmarshal([]byte(C.GoString(raw)), &s); err != nil {
		return result(err)
	}
	name := C.CString(s.Name)
	defer C.free(unsafe.Pointer(name))
	var flags C.uint
	s.Index = uint32(C.linkInfo(name, &flags))
	var f net.Flags
	if flags&C.IFF_UP != 0 {
		f |= net.FlagUp
	}
	if flags&C.IFF_RUNNING != 0 {
		f |= net.FlagRunning
	}
	if flags&C.IFF_LOOPBACK != 0 {
		f |= net.FlagLoopback
	}
	if flags&C.IFF_BROADCAST != 0 {
		f |= net.FlagBroadcast
	}
	if flags&C.IFF_MULTICAST != 0 {
		f |= net.FlagMulticast
	}
	if flags&C.IFF_POINTOPOINT != 0 {
		f |= net.FlagPointToPoint
	}
	s.Facts.Flags = uint32(f)
	if s.Index == 0 || C.GoString(name) != s.Name {
		return result(errors.New("cannot read local interface index or flags"))
	}
	s.DNS = systemDNS(s.DNS)
	data, err := json.Marshal([]snapshot{s})
	if err != nil {
		return result(err)
	}
	if err = core.SetNetworkInterfaces(string(data)); err != nil {
		return result(err)
	}
	core.SetDefaultInterface(s.Name, int(s.Index))
	links[uint32(handle)] = s
	*index = C.uint(s.Index)
	return nil
}

func main() {}
