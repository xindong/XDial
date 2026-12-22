//go:build harmony && arm64

package main

/*
#include <stdlib.h>
#include <arpa/inet.h>
#ifdef __OHOS__
#include <netdb.h>
#include <network/netmanager/net_connection.h>
#endif

static int endpointIPv4(char *host, int id, char *out) {
#ifdef __OHOS__
    struct addrinfo hints = {0}, *result = NULL;
    hints.ai_family = AF_INET;
    hints.ai_socktype = SOCK_STREAM;
    if (id <= 0 || OH_NetConn_GetAddrInfo(host, NULL, &hints, &result, id) != 0) return 0;
    int found = 0;
    for (struct addrinfo *it = result; it; it = it->ai_next) {
        if (it->ai_family != AF_INET || !it->ai_addr || it->ai_addrlen < sizeof(struct sockaddr_in)) continue;
        struct sockaddr_in *addr = (struct sockaddr_in *)it->ai_addr;
        if (inet_ntop(AF_INET, &addr->sin_addr, out, INET_ADDRSTRLEN)) { found = 1; break; }
    }
    if (result) OH_NetConn_FreeDnsResult(result);
    return found;
#else
    return 0;
#endif
}
*/
import "C"

import (
	"context"
	"strings"
	"unsafe"

	"github.com/kafeifei/xdial/core/libbox"
)

type cancelLookup func()

func (c cancelLookup) Cancel() { c() }

// Only the VPN gateway uses the captured system network. Business DNS stays
// inside sing-box. The synchronous OS lookup cannot be interrupted, so drop
// its reply when the shared resolver cancels or times out.
func (n underlay) LookupIPv4(host string, answer *libbox.AndroidServerAnswer) libbox.AndroidLookupCancel {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer cancel()
		if n <= 0 || host == "" || strings.ContainsRune(host, 0) {
			answer.Failure(false)
			return
		}
		name := C.CString(host)
		defer C.free(unsafe.Pointer(name))
		var ip [C.INET_ADDRSTRLEN]C.char
		ok := C.endpointIPv4(name, C.int(n), &ip[0])
		if ctx.Err() != nil {
			return
		}
		if ok == 0 {
			answer.Failure(false)
			return
		}
		answer.Success(C.GoString(&ip[0]))
	}()
	return cancelLookup(cancel)
}
