//go:build harmony && arm64

package main

// #include <stdlib.h>
import "C"
import (
	"encoding/json"
	"fmt"
	"net"
	"unsafe"
)

//export XDialVerify
func XDialVerify(raw *C.char) *C.char {
	var netInfo struct {
		DNS []string `json:"dns"`
	}
	if err := json.Unmarshal([]byte(C.GoString(raw)), &netInfo); err != nil {
		return result(err)
	}
	for _, address := range netInfo.DNS {
		if net.ParseIP(address) == nil {
			continue
		}
		id := newHandle()
		var index C.uint
		if msg := XDialNetwork(id, raw, &index); msg != nil {
			C.free(unsafe.Pointer(XDialRelease(id)))
			return msg
		}
		registry.Lock()
		core := registry.cores[uint32(id)]
		registry.Unlock()
		err := verify(core, net.JoinHostPort(address, "53"), "example.com", 443, nil)
		if msg := XDialRelease(id); msg != nil {
			return msg
		}
		return result(err)
	}
	return result(fmt.Errorf("no system DNS address"))
}
