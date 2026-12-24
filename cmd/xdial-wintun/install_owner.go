package main

import "errors"

const installOwnerRefused = 47 // -install-adapter, handled by service.nsi

var errInstallOwner = errors.New("cannot verify XDial service desktop owner")

func installDesktopUser(shellPID uint32, identity func(uint32, bool, bool) (string, error)) (string, error) {
	if shellPID == 0 {
		return "", errInstallOwner
	}
	// Explorer may itself be elevated under the desktop's UAC policy.
	sid, err := identity(shellPID, false, true)
	if err != nil || sid == "" {
		return "", errInstallOwner
	}
	return sid, nil
}

func canRecoverBroker(desktop, bound string, verified bool) bool {
	return verified && desktop != "" && desktop == bound
}
