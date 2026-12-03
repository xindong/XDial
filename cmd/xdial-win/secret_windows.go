//go:build windows

package main

import (
	"encoding/base64"
	"fmt"
	"strings"
	"unsafe"

	"github.com/kafeifei/xdial/core/config"
	"golang.org/x/sys/windows"
)

const dpapiPrefix = "dpapi:"

func protectSecret(plain string) (string, error) {
	if plain == "" || strings.HasPrefix(plain, dpapiPrefix) {
		return plain, nil
	}
	inBytes := []byte(plain)
	inBlob := windows.DataBlob{
		Size: uint32(len(inBytes)),
		Data: &inBytes[0],
	}
	var outBlob windows.DataBlob
	if err := windows.CryptProtectData(&inBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outBlob); err != nil {
		return "", fmt.Errorf("DPAPI protect secret: %w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))

	enc := unsafe.Slice(outBlob.Data, outBlob.Size)
	return dpapiPrefix + base64.StdEncoding.EncodeToString(enc), nil
}

func unprotectSecret(stored string) (string, error) {
	if stored == "" || !strings.HasPrefix(stored, dpapiPrefix) {
		return stored, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, dpapiPrefix))
	if err != nil {
		return "", fmt.Errorf("decode DPAPI secret: %w", err)
	}
	if len(raw) == 0 {
		return "", nil
	}
	inBlob := windows.DataBlob{
		Size: uint32(len(raw)),
		Data: &raw[0],
	}
	var outBlob windows.DataBlob
	if err := windows.CryptUnprotectData(&inBlob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outBlob); err != nil {
		return "", fmt.Errorf("DPAPI unprotect secret: %w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))

	plain := unsafe.Slice(outBlob.Data, outBlob.Size)
	return string(plain), nil
}

func cloneProfileWithSecrets(p *config.Profile, transform func(string) (string, error)) (*config.Profile, error) {
	if p == nil {
		return nil, nil
	}
	cp := *p
	cp.Lines = make([]config.Line, len(p.Lines))
	for i, l := range p.Lines {
		var err error
		if l.VPNPassword, err = transform(l.VPNPassword); err != nil {
			return nil, err
		}
		if l.TrojanPassword, err = transform(l.TrojanPassword); err != nil {
			return nil, err
		}
		if l.SSPass, err = transform(l.SSPass); err != nil {
			return nil, err
		}
		if l.VMessUUID, err = transform(l.VMessUUID); err != nil {
			return nil, err
		}
		if l.AnyTLSPassword, err = transform(l.AnyTLSPassword); err != nil {
			return nil, err
		}
		if l.TailscaleAuthKey, err = transform(l.TailscaleAuthKey); err != nil {
			return nil, err
		}
		cp.Lines[i] = l
	}
	return &cp, nil
}

func stripVPNCredentials(p *config.Profile) bool {
	return stripUnrememberedVPNCredentials(p, nil)
}

func stripUnrememberedVPNCredentials(p *config.Profile, remembered map[string]bool) bool {
	if p == nil {
		return false
	}
	stripped := false
	for i := range p.Lines {
		if p.Lines[i].Type == config.LineTypeVPN {
			if remembered != nil && remembered[p.Lines[i].ID] {
				continue
			}
			if p.Lines[i].VPNUsername != "" || p.Lines[i].VPNPassword != "" {
				p.Lines[i].VPNUsername = ""
				p.Lines[i].VPNPassword = ""
				stripped = true
			}
		}
	}
	return stripped
}

func sanitizeProfileForShare(p *config.Profile) *config.Profile {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Lines = make([]config.Line, len(p.Lines))
	for i, l := range p.Lines {
		if l.Type == config.LineTypeVPN {
			l.VPNUsername = ""
			l.VPNPassword = ""
		}
		l.TailscaleAuthKey = ""
		cp.Lines[i] = l
	}
	return &cp
}
