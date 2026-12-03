//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	internetSettingsKeyPath       = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	internetOptionSettingsChanged = 39
	internetOptionRefresh         = 37
	// Only bypass loopback and home/office 192.168.* LAN; keep 10.* and 172.16-31.*
	// routed through XDial so corporate VPN internal IPs work in system-proxy mode too.
	defaultProxyBypass = "localhost;127.*;192.168.*;<local>"
)

var (
	modWininet          = windows.NewLazySystemDLL("wininet.dll")
	procInternetSetOptW = modWininet.NewProc("InternetSetOptionW")
)

type systemProxySnapshot struct {
	Active           bool   `json:"active"`
	HasProxyEnable   bool   `json:"has_proxy_enable"`
	ProxyEnable      uint32 `json:"proxy_enable"`
	HasProxyServer   bool   `json:"has_proxy_server"`
	ProxyServer      string `json:"proxy_server"`
	HasProxyOverride bool   `json:"has_proxy_override"`
	ProxyOverride    string `json:"proxy_override"`
	AppliedServer    string `json:"applied_server"`
}

type SystemProxyManager struct {
	mu         sync.Mutex
	backupPath string
	enabled    bool
	applied    string
	backup     *systemProxySnapshot
}

func NewSystemProxyManager(dataDir string) *SystemProxyManager {
	return &SystemProxyManager{
		backupPath: filepath.Join(dataDir, "sysproxy-backup.json"),
	}
}

// RecoverStaleBackup restores a leftover system proxy snapshot from an unclean exit
// if the registry still points to the previously applied XDial proxy server.
func (m *SystemProxyManager) RecoverStaleBackup() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	raw, err := os.ReadFile(m.backupPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var snap systemProxySnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		_ = os.Remove(m.backupPath)
		return nil
	}
	if !snap.Active {
		_ = os.Remove(m.backupPath)
		return nil
	}

	cur, err := readInternetSettings()
	if err == nil && cur.ProxyEnable == 1 && cur.ProxyServer == snap.AppliedServer {
		if err := writeInternetSettings(&snap); err != nil {
			return err
		}
		notifyWinINetChanged()
	}
	_ = os.Remove(m.backupPath)
	return nil
}

func (m *SystemProxyManager) Enabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enabled
}

func (m *SystemProxyManager) AppliedServer() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.applied
}

func (m *SystemProxyManager) Enable(proxyAddr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.enabled && m.applied == proxyAddr {
		return nil
	}
	if m.backup == nil {
		snap, err := readInternetSettings()
		if err != nil {
			return fmt.Errorf("read Windows Internet Settings: %w", err)
		}
		snap.Active = true
		snap.AppliedServer = proxyAddr
		m.backup = snap
	} else {
		m.backup.AppliedServer = proxyAddr
	}
	if err := m.saveBackupLocked(m.backup); err != nil {
		return err
	}

	target := &systemProxySnapshot{
		HasProxyEnable:   true,
		ProxyEnable:      1,
		HasProxyServer:   true,
		ProxyServer:      proxyAddr,
		HasProxyOverride: true,
		ProxyOverride:    defaultProxyBypass,
	}
	if err := writeInternetSettings(target); err != nil {
		return fmt.Errorf("apply Windows system proxy: %w", err)
	}
	notifyWinINetChanged()
	m.enabled = true
	m.applied = proxyAddr
	return nil
}

func (m *SystemProxyManager) Disable() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.enabled && m.backup == nil {
		return nil
	}
	if m.backup != nil {
		if err := writeInternetSettings(m.backup); err != nil {
			return fmt.Errorf("restore Windows system proxy: %w", err)
		}
		notifyWinINetChanged()
	}
	m.enabled = false
	m.applied = ""
	m.backup = nil
	_ = os.Remove(m.backupPath)
	return nil
}

func (m *SystemProxyManager) saveBackupLocked(snap *systemProxySnapshot) error {
	if err := os.MkdirAll(filepath.Dir(m.backupPath), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.backupPath, data, 0o600)
}

func readInternetSettings() (*systemProxySnapshot, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return nil, err
	}
	defer k.Close()

	snap := &systemProxySnapshot{}
	if v, _, err := k.GetIntegerValue("ProxyEnable"); err == nil {
		snap.HasProxyEnable = true
		snap.ProxyEnable = uint32(v)
	}
	if v, _, err := k.GetStringValue("ProxyServer"); err == nil {
		snap.HasProxyServer = true
		snap.ProxyServer = v
	}
	if v, _, err := k.GetStringValue("ProxyOverride"); err == nil {
		snap.HasProxyOverride = true
		snap.ProxyOverride = v
	}
	return snap, nil
}

func writeInternetSettings(snap *systemProxySnapshot) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, internetSettingsKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	if snap.HasProxyEnable {
		if err := k.SetDWordValue("ProxyEnable", snap.ProxyEnable); err != nil {
			return err
		}
	} else {
		if err := k.SetDWordValue("ProxyEnable", 0); err != nil {
			return err
		}
	}

	if snap.HasProxyServer {
		if err := k.SetStringValue("ProxyServer", snap.ProxyServer); err != nil {
			return err
		}
	} else {
		_ = k.DeleteValue("ProxyServer")
	}

	if snap.HasProxyOverride {
		if err := k.SetStringValue("ProxyOverride", snap.ProxyOverride); err != nil {
			return err
		}
	} else {
		_ = k.DeleteValue("ProxyOverride")
	}
	return nil
}

func notifyWinINetChanged() {
	_, _, _ = procInternetSetOptW.Call(0, internetOptionSettingsChanged, 0, 0)
	_, _, _ = procInternetSetOptW.Call(0, internetOptionRefresh, 0, 0)
}
