//go:build windows

package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/libbox"
	"github.com/kafeifei/xdial/core/subscription"
)

type ConnState string

const (
	StateDisconnected ConnState = "disconnected"
	StateConnecting   ConnState = "connecting"
	StateConnected    ConnState = "connected"
	StateSwitching    ConnState = "switching"
	StateError        ConnState = "error"
)

type AppSettings struct {
	ListenPort      int  `json:"listen_port"`
	AutoSystemProxy bool `json:"auto_system_proxy"`
	TUNMode         bool `json:"tun_mode"`
}

func defaultSettings() AppSettings {
	return AppSettings{
		ListenPort:      10808,
		AutoSystemProxy: false,
		TUNMode:         true,
	}
}

type LogEntry struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

type StatusSnapshot struct {
	State           ConnState         `json:"state"`
	LastError       string            `json:"last_error,omitempty"`
	ActiveScenario  string            `json:"active_scenario_id"`
	ScenarioName    string            `json:"active_scenario_name"`
	ProxyAddr       string            `json:"proxy_addr"`
	ListenPort      int               `json:"listen_port"`
	SystemProxy     bool              `json:"system_proxy"`
	AutoSystemProxy bool              `json:"auto_system_proxy"`
	TUNMode         bool              `json:"tun_mode"`
	TUNActive       bool              `json:"tun_active"`
	IsAdmin         bool              `json:"is_admin"`
	ActiveConns     int64             `json:"active_conns"`
	BytesUp         int64             `json:"bytes_up"`
	BytesDown       int64             `json:"bytes_down"`
	ConnectedSince  int64             `json:"connected_since,omitempty"`
	ProfileSource   string            `json:"profile_source"`
	Scenarios       []ScenarioSummary `json:"scenarios"`
	Lines           []LineSummary     `json:"lines"`
	VPNLines        []VPNLineView     `json:"vpn_lines"`
	RuleSets        []RuleSetSummary  `json:"rule_sets"`
	DataDir         string            `json:"data_dir"`
}

type ScenarioSummary struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	DefaultLineID string `json:"default_line_id"`
	BindingCount  int    `json:"binding_count"`
}

type LineSummary struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Enabled bool   `json:"enabled"`
	Detail  string `json:"detail,omitempty"`
}

type RuleSetSummary struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Enabled bool   `json:"enabled"`
	Detail  string `json:"detail,omitempty"`
}

type sessionPayload struct {
	ConfigJSON            string            `json:"config_json"`
	LineRuntimeIdentities map[string]string `json:"line_runtime_identities"`
	AnyConnect            *struct {
		LineID        string `json:"line_id"`
		Server        string `json:"server"`
		Username      string `json:"username"`
		Password      string `json:"password"`
		AllowInsecure bool   `json:"allow_insecure"`
	} `json:"anyconnect,omitempty"`
	Tailscale *struct {
		IdentityProfileID string `json:"identity_profile_id"`
		EndpointTag       string `json:"endpoint_tag"`
		ExitNode          string `json:"exit_node"`
		MagicDNSEnabled   bool   `json:"magic_dns_enabled"`
	} `json:"tailscale,omitempty"`
}

type AppController struct {
	mu       sync.Mutex
	dataDir  string
	settings AppSettings

	profile       *config.Profile
	profileSource string
	rememberedVPN map[string]bool

	state          ConnState
	lastError      string
	connectedSince time.Time
	tunActive      bool

	box      *libbox.Libbox
	proxy    *MixedProxyServer
	sysProxy *SystemProxyManager

	logs    []LogEntry
	logFile *os.File

	onChange      func()
	onRequestQuit func()
}

func NewAppController(dataDir string, onChange func()) (*AppController, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	c := &AppController{
		dataDir:       dataDir,
		settings:      defaultSettings(),
		rememberedVPN: map[string]bool{},
		state:         StateDisconnected,
		proxy:         NewMixedProxyServer(),
		sysProxy:      NewSystemProxyManager(dataDir),
		onChange:      onChange,
	}

	if lf, err := os.OpenFile(filepath.Join(dataDir, "xdial-win.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		c.logFile = lf
	}

	if err := c.sysProxy.RecoverStaleBackup(); err != nil {
		c.logf("WARN", "恢復遺留系統代理設定失敗: %v", err)
	}
	c.loadSettings()
	if err := c.loadSavedProfile(); err != nil {
		if bundledErr := c.loadBundledTemplateProfile(); bundledErr != nil {
			c.profile = starterProfile()
			c.profileSource = "內建快速入門配置（直連）"
			_ = c.saveProfileLocked()
			c.logf("INFO", "已載入內建入門配置，可至「公司 VPN」或「匯入配置」設定")
		}
	}
	return c, nil
}

func (c *AppController) SetOnChange(fn func()) {
	c.mu.Lock()
	c.onChange = fn
	c.mu.Unlock()
}

func (c *AppController) SetOnRequestQuit(fn func()) {
	c.mu.Lock()
	c.onRequestQuit = fn
	c.mu.Unlock()
}

func (c *AppController) notifyChange() {
	c.mu.Lock()
	fn := c.onChange
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (c *AppController) logf(level, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	entry := LogEntry{
		Time:    time.Now().Format("15:04:05"),
		Level:   level,
		Message: msg,
	}
	c.mu.Lock()
	c.logs = append(c.logs, entry)
	if len(c.logs) > 250 {
		c.logs = c.logs[len(c.logs)-250:]
	}
	if c.logFile != nil {
		_, _ = fmt.Fprintf(c.logFile, "%s [%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), level, msg)
	}
	c.mu.Unlock()
}

func (c *AppController) Logs() []LogEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]LogEntry, len(c.logs))
	copy(out, c.logs)
	return out
}

func (c *AppController) DataDir() string {
	return c.dataDir
}

func (c *AppController) Status() StatusSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	activeConns, up, down := c.proxy.Stats()
	snap := StatusSnapshot{
		State:           c.state,
		LastError:       c.lastError,
		ProxyAddr:       c.proxy.ListenAddr(),
		ListenPort:      c.settings.ListenPort,
		SystemProxy:     c.sysProxy.Enabled(),
		AutoSystemProxy: c.settings.AutoSystemProxy,
		TUNMode:         c.settings.TUNMode,
		TUNActive:       c.tunActive,
		IsAdmin:         isProcessElevated(),
		ActiveConns:     activeConns,
		BytesUp:         up,
		BytesDown:       down,
		ProfileSource:   c.profileSource,
		DataDir:         c.dataDir,
	}
	if !c.connectedSince.IsZero() && (c.state == StateConnected || c.state == StateSwitching) {
		snap.ConnectedSince = c.connectedSince.Unix()
	}
	if c.profile != nil {
		snap.ActiveScenario = c.profile.ActiveScenarioID
		if sc := c.profile.ActiveScenario(); sc != nil {
			snap.ScenarioName = sc.Name
		}
		for _, sc := range c.profile.Scenarios {
			snap.Scenarios = append(snap.Scenarios, ScenarioSummary{
				ID:            sc.ID,
				Name:          sc.Name,
				DefaultLineID: sc.DefaultLineID,
				BindingCount:  len(sc.Bindings),
			})
		}
		for _, l := range c.profile.Lines {
			snap.Lines = append(snap.Lines, LineSummary{
				ID:      l.ID,
				Name:    l.Name,
				Type:    string(l.Type),
				Enabled: l.Enabled,
				Detail:  describeLine(l),
			})
		}
		snap.VPNLines = c.buildVPNViewsLocked()
		for _, r := range c.profile.RuleSets {
			snap.RuleSets = append(snap.RuleSets, RuleSetSummary{
				ID:      r.ID,
				Name:    r.Name,
				Type:    string(r.Type),
				Enabled: r.Enabled,
				Detail:  describeRuleSet(r),
			})
		}
	}
	return snap
}

func (c *AppController) RawProfileJSON() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.profile == nil {
		return nil, errors.New("no profile loaded")
	}
	return json.MarshalIndent(sanitizeProfileForShare(c.profile), "", "  ")
}

func (c *AppController) ShareTemplateJSON() ([]byte, error) {
	return c.RawProfileJSON()
}

func (c *AppController) UpdateSettings(port int, autoSysProxy bool) error {
	if port < 1024 || port > 65535 {
		return fmt.Errorf("代理埠必須介於 1024 到 65535 之間")
	}
	c.mu.Lock()
	oldPort := c.settings.ListenPort
	wasConnected := c.state == StateConnected
	c.settings.ListenPort = port
	c.settings.AutoSystemProxy = autoSysProxy
	err := c.saveSettingsLocked()
	c.mu.Unlock()
	if err != nil {
		return err
	}
	c.logf("INFO", "已更新設定：本地代理埠=%d，連線時自動開啟系統代理=%v", port, autoSysProxy)
	c.notifyChange()

	if wasConnected && oldPort != port {
		c.logf("INFO", "代理埠已變更，正在重新套用本地監聽...")
		if err := c.Reconnect(); err != nil {
			return err
		}
	}
	return nil
}

func (c *AppController) LoadProfileFromFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("讀取配置檔失敗: %w", err)
	}
	return c.ImportProfileJSON(raw, filepath.Base(path))
}

func (c *AppController) ImportProfileJSON(raw []byte, sourceName string) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return errors.New("配置內容不可為空")
	}

	var parsed *config.Profile
	// Detect XDial Document format (contains top-level "xdial" block, e.g. profile-next-company.json)
	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
		return fmt.Errorf("JSON 格式無效: %w", err)
	}
	if _, hasXDial := probe["xdial"]; hasXDial {
		p, err := config.ImportProfileDocument([]byte(trimmed), "win-import")
		if err != nil {
			return fmt.Errorf("解析 XDial 文件格式失敗: %w", err)
		}
		parsed = p
	} else {
		p, err := config.ParseRuntimeProfile([]byte(trimmed))
		if err != nil {
			return fmt.Errorf("解析 XDial 執行期配置失敗: %w", err)
		}
		parsed = p
	}

	stripVPNCredentials(parsed)
	ensureProfileValidDefaults(parsed)
	if _, err := config.BuildConnectionPlan(parsed); err != nil {
		return fmt.Errorf("配置驗證失敗: %w", err)
	}

	c.mu.Lock()
	wasConnected := c.state == StateConnected
	c.profile = parsed
	c.rememberedVPN = map[string]bool{}
	if sourceName == "" {
		sourceName = "手動匯入 JSON"
	}
	c.profileSource = sourceName
	c.lastError = ""
	err := c.saveProfileLocked()
	c.mu.Unlock()
	if err != nil {
		return err
	}

	c.logf("INFO", "已匯入配置「%s」（%d 條線路、%d 個規則集、%d 個場景）",
		sourceName, len(parsed.Lines), len(parsed.RuleSets), len(parsed.Scenarios))
	c.notifyChange()

	if wasConnected {
		return c.SwitchScenario(parsed.ActiveScenarioID)
	}
	return nil
}

func (c *AppController) ImportSubscription(subURL, content, format, name string) error {
	res, err := subscription.Parse(strings.TrimSpace(subURL), content, format)
	if err != nil {
		return fmt.Errorf("解析訂閱失敗: %w", err)
	}
	if len(res.Lines) == 0 {
		return errors.New("訂閱中未解析到可用節點")
	}
	ns := "sub"
	if name == "" {
		if subURL != "" {
			if u, err := url.Parse(subURL); err == nil && u.Host != "" {
				name = u.Host
			}
		}
		if name == "" {
			name = "匯入訂閱"
		}
	}
	prof, err := config.ImportSubscriptionProfile(ns, res.Lines, res.ProxyGroups, res.Rules, false)
	if err != nil {
		return fmt.Errorf("轉換訂閱為 XDial 配置失敗: %w", err)
	}
	ensureProfileValidDefaults(prof)
	if _, err := config.BuildConnectionPlan(prof); err != nil {
		return fmt.Errorf("訂閱配置驗證失敗: %w", err)
	}

	c.mu.Lock()
	wasConnected := c.state == StateConnected
	c.profile = prof
	c.profileSource = "訂閱: " + name
	c.lastError = ""
	err = c.saveProfileLocked()
	c.mu.Unlock()
	if err != nil {
		return err
	}

	c.logf("INFO", "已匯入訂閱「%s」（%d 條線路、%d 個規則集、%d 個場景）",
		name, len(prof.Lines), len(prof.RuleSets), len(prof.Scenarios))
	c.notifyChange()

	if wasConnected {
		return c.SwitchScenario(prof.ActiveScenarioID)
	}
	return nil
}

func (c *AppController) SelectScenario(scenarioID string) error {
	c.mu.Lock()
	if c.profile == nil {
		c.mu.Unlock()
		return errors.New("尚未載入配置")
	}
	found := false
	for _, sc := range c.profile.Scenarios {
		if sc.ID == scenarioID {
			found = true
			break
		}
	}
	if !found {
		c.mu.Unlock()
		return fmt.Errorf("找不到場景 %q", scenarioID)
	}
	wasConnected := c.state == StateConnected
	if wasConnected {
		if targetSc := findScenarioByID(c.profile, scenarioID); targetSc != nil {
			if missing := missingVPNCredentialsForScenario(c.profile, targetSc); missing != nil {
				c.mu.Unlock()
				return fmt.Errorf("「%s」尚未輸入公司 AD 帳號與密碼，請先填寫帳密後再切換", missing.Name)
			}
		}
	}
	c.profile.ActiveScenarioID = scenarioID
	_ = c.saveProfileLocked()
	c.mu.Unlock()

	c.notifyChange()
	if wasConnected {
		return c.SwitchScenario(scenarioID)
	}
	c.logf("INFO", "已選擇場景：%s（尚未連線）", scenarioID)
	return nil
}

func findScenarioByID(p *config.Profile, id string) *config.Scenario {
	if p == nil {
		return nil
	}
	for i := range p.Scenarios {
		if p.Scenarios[i].ID == id {
			return &p.Scenarios[i]
		}
	}
	return nil
}

// missingVPNCredentialsForScenario returns the first enabled VPN line referenced
// by sc that is missing either username or password.
func missingVPNCredentialsForScenario(p *config.Profile, sc *config.Scenario) *config.Line {
	if p == nil || sc == nil {
		return nil
	}
	lineIDs := make([]string, 0, len(sc.Bindings)+1)
	for _, b := range sc.Bindings {
		if b.LineID != "" {
			lineIDs = append(lineIDs, b.LineID)
		}
	}
	if sc.DefaultLineID != "" {
		lineIDs = append(lineIDs, sc.DefaultLineID)
	}
	seen := map[string]bool{}
	for _, id := range lineIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		l := p.FindLine(id)
		if l != nil && l.Enabled && l.Type == config.LineTypeVPN {
			if strings.TrimSpace(l.VPNUsername) == "" || strings.TrimSpace(l.VPNPassword) == "" {
				return l
			}
		}
	}
	return nil
}

func (c *AppController) Connect() error {
	c.mu.Lock()
	if c.state == StateConnecting || c.state == StateSwitching {
		c.mu.Unlock()
		return errors.New("正在連線或切換中，請稍候")
	}
	if c.state == StateConnected && c.box != nil && c.box.IsRunning() {
		c.mu.Unlock()
		return nil
	}
	if c.profile == nil {
		c.mu.Unlock()
		return errors.New("尚未載入配置")
	}
	if missing := missingVPNCredentialsForScenario(c.profile, c.profile.ActiveScenario()); missing != nil {
		c.mu.Unlock()
		return fmt.Errorf("「%s」尚未輸入公司 AD 帳號與密碼，請先填寫帳密後再連線", missing.Name)
	}
	profBytes, err := json.Marshal(c.profile)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	listenPort := c.settings.ListenPort
	autoSysProxy := c.settings.AutoSystemProxy
	wantTUN := c.settings.TUNMode
	profileCopy := c.profile
	scenarioName := c.profile.ActiveScenarioID
	if sc := c.profile.ActiveScenario(); sc != nil {
		scenarioName = sc.Name
	}
	c.state = StateConnecting
	c.lastError = ""
	c.tunActive = false
	c.mu.Unlock()
	c.notifyChange()

	useTUN := false
	if wantTUN {
		if isProcessElevated() {
			useTUN = true
		} else {
			c.logf("WARN", "已勾選 TUN 模式但目前非系統管理員權限，暫以本地代理模式啟動（請於面板點擊開啟 TUN 觸發提權）")
		}
	}

	modeDesc := "本地代理模式"
	if useTUN {
		modeDesc = "TUN 虛擬網卡模式 (XDialTun)"
	}
	c.logf("INFO", "正在啟動 XDial 核心（場景：%s · %s）...", scenarioName, modeDesc)

	internalPort, err := reserveLoopbackPort()
	if err != nil {
		return c.failConnect(fmt.Errorf("配置內部回環埠失敗: %w", err))
	}
	socksUser := "xdw-" + randomHex(8)
	socksPass := randomHex(16)

	netSnap, err := captureWindowsNetworkSnapshot()
	if err != nil {
		return c.failConnect(fmt.Errorf("讀取 Windows 網路介面失敗: %w", err))
	}

	sess, adaptedConfig, err := c.compileSession(profBytes, profileCopy, internalPort, socksUser, socksPass, netSnap, useTUN)
	if err != nil {
		return c.failConnect(err)
	}

	lb := libbox.New(&controllerCallback{ctrl: c})
	if useTUN {
		lb.SetTunOpener(windowsTunOpener)
	}
	lb.SetDefaultInterface(netSnap.DefaultName, netSnap.DefaultIndex)
	if err := lb.SetNetworkInterfaces(netSnap.InterfacesJSON); err != nil {
		return c.failConnect(fmt.Errorf("套用網路介面快照失敗: %w", err))
	}

	if err := startLibboxSession(lb, sess, adaptedConfig); err != nil {
		_ = lb.Stop()
		return c.failConnect(fmt.Errorf("啟動 sing-box 核心失敗: %w", err))
	}

	up := upstreamSOCKS{
		addr:     fmt.Sprintf("127.0.0.1:%d", internalPort),
		username: socksUser,
		password: socksPass,
	}
	proxyAddr, err := c.proxy.Start(fmt.Sprintf("127.0.0.1:%d", listenPort), up)
	if err != nil {
		_ = lb.Stop()
		return c.failConnect(err)
	}
	c.proxy.ResetTraffic()

	c.mu.Lock()
	c.box = lb
	c.state = StateConnected
	c.lastError = ""
	c.tunActive = useTUN
	c.connectedSince = time.Now()
	c.mu.Unlock()

	if useTUN {
		c.logf("INFO", "XDial 已連線（TUN 模式已啟用：%s，本地混合代理：%s）", tunInterfaceName, proxyAddr)
	} else {
		c.logf("INFO", "XDial 已連線！本地代理（HTTP/SOCKS5 混合）：%s", proxyAddr)
	}

	if autoSysProxy {
		if err := c.sysProxy.Enable(proxyAddr); err != nil {
			c.logf("WARN", "自動開啟系統代理失敗: %v", err)
		} else {
			c.logf("INFO", "已自動開啟 Windows 系統代理 -> %s", proxyAddr)
		}
	}
	c.notifyChange()
	return nil
}

func (c *AppController) SwitchScenario(scenarioID string) error {
	c.mu.Lock()
	if targetSc := findScenarioByID(c.profile, scenarioID); targetSc != nil {
		if missing := missingVPNCredentialsForScenario(c.profile, targetSc); missing != nil {
			c.mu.Unlock()
			return fmt.Errorf("「%s」尚未輸入公司 AD 帳號與密碼，請先填寫帳密後再切換", missing.Name)
		}
	}
	if c.state != StateConnected || c.box == nil || !c.box.IsRunning() {
		if c.profile != nil {
			c.profile.ActiveScenarioID = scenarioID
			_ = c.saveProfileLocked()
		}
		c.mu.Unlock()
		return c.Connect()
	}
	c.profile.ActiveScenarioID = scenarioID
	_ = c.saveProfileLocked()
	if c.tunActive {
		// Wintun owns a single named adapter (XDialTun), so switch cleanly via fast reconnect.
		c.mu.Unlock()
		c.logf("INFO", "TUN 模式切換場景 -> %s（重建虛擬網卡路由）...", scenarioID)
		return c.Reconnect()
	}
	profBytes, err := json.Marshal(c.profile)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	profileCopy := c.profile
	scenarioName := scenarioID
	if sc := c.profile.ActiveScenario(); sc != nil {
		scenarioName = sc.Name
	}
	lb := c.box
	c.state = StateSwitching
	c.lastError = ""
	c.mu.Unlock()
	c.notifyChange()

	c.logf("INFO", "正在熱切換場景 -> %s ...", scenarioName)

	internalPort, err := reserveLoopbackPort()
	if err != nil {
		c.restoreConnectedAfterSwitchErr(err)
		return err
	}
	socksUser := "xdw-" + randomHex(8)
	socksPass := randomHex(16)

	netSnap, err := captureWindowsNetworkSnapshot()
	if err != nil {
		c.restoreConnectedAfterSwitchErr(err)
		return err
	}
	sess, adaptedConfig, err := c.compileSession(profBytes, profileCopy, internalPort, socksUser, socksPass, netSnap, false)
	if err != nil {
		c.restoreConnectedAfterSwitchErr(err)
		return err
	}

	if err := prepareSwitchSession(lb, sess, adaptedConfig, netSnap); err != nil {
		c.logf("WARN", "熱切換準備失敗 (%v)，改用乾淨重連...", err)
		_ = c.disconnectInternal(false)
		return c.Connect()
	}
	if err := lb.CommitPreparedSwitch(); err != nil {
		_ = lb.AbortPreparedSwitch()
		c.logf("WARN", "熱切換提交失敗 (%v)，改用乾淨重連...", err)
		_ = c.disconnectInternal(false)
		return c.Connect()
	}

	c.proxy.UpdateUpstream(upstreamSOCKS{
		addr:     fmt.Sprintf("127.0.0.1:%d", internalPort),
		username: socksUser,
		password: socksPass,
	})
	_ = lb.RetireCommittedSwitch()

	c.mu.Lock()
	c.state = StateConnected
	c.lastError = ""
	c.mu.Unlock()
	c.logf("INFO", "已無縫切換至場景：%s", scenarioName)
	c.notifyChange()
	return nil
}

func (c *AppController) restoreConnectedAfterSwitchErr(err error) {
	c.mu.Lock()
	if c.box != nil && c.box.IsRunning() {
		c.state = StateConnected
	} else {
		c.state = StateError
	}
	c.lastError = err.Error()
	c.mu.Unlock()
	c.logf("ERROR", "切換場景失敗: %v", err)
	c.notifyChange()
}

func (c *AppController) Reconnect() error {
	wasSysProxy := c.sysProxy.Enabled()
	if err := c.disconnectInternal(false); err != nil {
		return err
	}
	if err := c.Connect(); err != nil {
		return err
	}
	if wasSysProxy && !c.sysProxy.Enabled() {
		_ = c.SetSystemProxy(true)
	}
	return nil
}

func (c *AppController) Disconnect() error {
	return c.disconnectInternal(true)
}

func (c *AppController) disconnectInternal(clearVPNCreds bool) error {
	c.mu.Lock()
	lb := c.box
	c.box = nil
	c.state = StateDisconnected
	c.tunActive = false
	c.connectedSince = time.Time{}
	clearedCreds := false
	if clearVPNCreds {
		clearedCreds = stripUnrememberedVPNCredentials(c.profile, c.rememberedVPN)
	}
	c.mu.Unlock()

	if c.sysProxy.Enabled() {
		if err := c.sysProxy.Disable(); err != nil {
			c.logf("WARN", "還原 Windows 系統代理失敗: %v", err)
		} else {
			c.logf("INFO", "已還原 Windows 系統代理")
		}
	}
	_ = c.proxy.Stop()
	if lb != nil {
		_ = lb.Stop()
	}
	if clearedCreds {
		c.logf("INFO", "XDial 已斷開連線，並已清除本次暫存的 VPN 帳密")
	} else {
		c.logf("INFO", "XDial 已斷開連線")
	}
	c.notifyChange()
	return nil
}

func (c *AppController) Shutdown() {
	_ = c.Disconnect()
	c.mu.Lock()
	lf := c.logFile
	c.logFile = nil
	c.mu.Unlock()
	if lf != nil {
		_ = lf.Close()
	}
}

func (c *AppController) SetTUNMode(enable bool) (bool, error) {
	c.mu.Lock()
	prev := c.settings.TUNMode
	wasConnected := c.state == StateConnected
	quitFn := c.onRequestQuit
	c.settings.TUNMode = enable
	if err := c.saveSettingsLocked(); err != nil {
		c.settings.TUNMode = prev
		c.mu.Unlock()
		return false, err
	}
	c.mu.Unlock()

	if enable && !isProcessElevated() {
		c.logf("INFO", "正在請求 Windows 系統管理員權限以開啟 TUN 模式...")
		if err := relaunchElevatedWithTUN("--tun"); err != nil {
			c.mu.Lock()
			c.settings.TUNMode = prev
			_ = c.saveSettingsLocked()
			c.mu.Unlock()
			c.logf("WARN", "開啟 TUN 模式失敗: %v", err)
			c.notifyChange()
			return false, err
		}
		c.logf("INFO", "已啟動系統管理員版 XDial，目前非提權實例即將退出...")
		if quitFn != nil {
			go quitFn()
		}
		return true, nil
	}

	c.logf("INFO", "已%s TUN 模式", boolText(enable, "開啟", "關閉"))
	c.notifyChange()
	if wasConnected {
		if err := c.Reconnect(); err != nil {
			return false, err
		}
	} else if enable {
		if err := c.Connect(); err != nil {
			return false, err
		}
	}
	return false, nil
}

func (c *AppController) SetSystemProxy(enable bool) error {
	if !enable {
		if err := c.sysProxy.Disable(); err != nil {
			return err
		}
		c.logf("INFO", "已關閉 Windows 系統代理並還原原設定")
		c.notifyChange()
		return nil
	}
	addr := c.proxy.ListenAddr()
	if addr == "" {
		return errors.New("請先連線 XDial 後再開啟系統代理")
	}
	if err := c.sysProxy.Enable(addr); err != nil {
		return err
	}
	c.logf("INFO", "已開啟 Windows 系統代理 -> %s", addr)
	c.notifyChange()
	return nil
}

func (c *AppController) TestProxyConnectivity(testURL string) (int, int64, error) {
	addr := c.proxy.ListenAddr()
	if addr == "" {
		return 0, 0, errors.New("尚未連線")
	}
	if strings.TrimSpace(testURL) == "" {
		testURL = "https://cp.cloudflare.com/generate_204"
	}
	proxyURL, err := url.Parse("http://" + addr)
	if err != nil {
		return 0, 0, err
	}
	tr := &http.Transport{
		Proxy:             http.ProxyURL(proxyURL),
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: tr,
	}
	start := time.Now()
	req, err := http.NewRequest(http.MethodGet, testURL, nil)
	if err != nil {
		return 0, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	ms := time.Since(start).Milliseconds()
	c.logf("INFO", "代理連通性測試 (%s) -> HTTP %d (%dms)", testURL, resp.StatusCode, ms)
	return resp.StatusCode, ms, nil
}

func (c *AppController) failConnect(err error) error {
	c.mu.Lock()
	c.state = StateError
	c.lastError = err.Error()
	stripUnrememberedVPNCredentials(c.profile, c.rememberedVPN)
	c.mu.Unlock()
	c.logf("ERROR", "連線失敗: %v", err)
	c.notifyChange()
	return err
}

func (c *AppController) compileSession(
	profBytes []byte,
	profile *config.Profile,
	internalPort int,
	socksUser string,
	socksPass string,
	netSnap *windowsNetworkSnapshot,
	useTUN bool,
) (*sessionPayload, string, error) {
	systemDNSJSON, err := json.Marshal(netSnap.SystemDNS)
	if err != nil {
		return nil, "", err
	}
	rawSession, err := libbox.GenerateTransparentProxySession(
		string(profBytes),
		c.dataDir,
		internalPort,
		socksUser,
		socksPass,
		netSnap.DefaultName,
		string(systemDNSJSON),
	)
	if err != nil {
		return nil, "", fmt.Errorf("編譯 XDial 連線配置失敗: %w", err)
	}
	var sess sessionPayload
	if err := json.Unmarshal([]byte(rawSession), &sess); err != nil {
		return nil, "", fmt.Errorf("解碼編譯結果失敗: %w", err)
	}

	var adapted string
	if useTUN {
		adapted, err = adaptConfigForWindowsTUN(sess.ConfigJSON, profile, &sess, netSnap)
	} else {
		adapted, err = adaptConfigForWindowsLocalProxy(sess.ConfigJSON)
	}
	if err != nil {
		return nil, "", fmt.Errorf("適配 Windows 配置失敗: %w", err)
	}
	return &sess, adapted, nil
}

// adaptConfigForWindowsLocalProxy adjusts the generated sing-box config so it runs
// cleanly as a local proxy on Windows without Darwin-only system resolver hooks or
// single-NIC socket binding.
func adaptConfigForWindowsLocalProxy(configJSON string) (string, error) {
	var root map[string]any
	if err := json.Unmarshal([]byte(configJSON), &root); err != nil {
		return "", err
	}

	// Remove Darwin-only xdial_use_system_resolver so sing-box's native Windows
	// local DNS resolver (resolv_windows.go) handles Direct resolution cleanly.
	if dnsObj, ok := root["dns"].(map[string]any); ok {
		if servers, ok := dnsObj["servers"].([]any); ok {
			for _, item := range servers {
				if srv, ok := item.(map[string]any); ok {
					delete(srv, "xdial_use_system_resolver")
				}
			}
		}
	}

	// In local proxy mode we do not hijack Windows routing tables, so let Windows OS
	// routing choose the right underlay interface per destination.
	if routeObj, ok := root["route"].(map[string]any); ok {
		delete(routeObj, "default_interface")
	}

	out, err := json.Marshal(root)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type windowsProcessRule struct {
	Patterns []string
	Outbound string
}

func collectActiveProcessRules(profile *config.Profile, sess *sessionPayload) []windowsProcessRule {
	if profile == nil {
		return nil
	}
	sc := profile.ActiveScenario()
	if sc == nil {
		return nil
	}
	var out []windowsProcessRule
	for _, b := range sc.Bindings {
		rs := profile.FindRuleSet(b.RuleSetID)
		if rs == nil || !rs.Enabled || len(rs.Processes) == 0 {
			continue
		}
		outTag := "direct"
		if b.LineID != "" && b.LineID != "direct" {
			if sess != nil && sess.AnyConnect != nil && sess.AnyConnect.LineID == b.LineID {
				outTag = "vpn"
			} else if l := profile.FindLine(b.LineID); l != nil {
				if l.Type == config.LineTypeVPN {
					outTag = "vpn"
				} else {
					outTag = l.ID
				}
			}
		}
		var patterns []string
		for _, proc := range rs.Processes {
			if rx := processNameToWindowsRegex(proc); rx != "" {
				patterns = append(patterns, rx)
			}
		}
		if len(patterns) > 0 {
			out = append(out, windowsProcessRule{
				Patterns: patterns,
				Outbound: outTag,
			})
		}
	}
	return out
}

// adaptConfigForWindowsTUN adds a Wintun TUN inbound with anti-loop exclusions,
// physical-NIC DNS routing, and native Windows process-path rules (e.g. app.exe -> vpn).
func adaptConfigForWindowsTUN(
	configJSON string,
	profile *config.Profile,
	sess *sessionPayload,
	netSnap *windowsNetworkSnapshot,
) (string, error) {
	var root map[string]any
	if err := json.Unmarshal([]byte(configJSON), &root); err != nil {
		return "", err
	}

	primaryDNS := "223.5.5.5"
	if netSnap != nil && len(netSnap.SystemDNS) > 0 && netSnap.SystemDNS[0] != "" {
		primaryDNS = netSnap.SystemDNS[0]
	}

	// Use an explicit DNS dialer so the captured resolver can be reached via
	// the underlay interface instead of the Windows resolver's TUN adapter.
	if dnsObj, ok := root["dns"].(map[string]any); ok {
		if servers, ok := dnsObj["servers"].([]any); ok {
			for i, item := range servers {
				if srv, ok := item.(map[string]any); ok {
					delete(srv, "xdial_use_system_resolver")
					if srv["type"] == "local" {
						servers[i] = map[string]any{
							"type":        "udp",
							"tag":         srv["tag"],
							"server":      primaryDNS,
							"server_port": 53,
						}
					}
				}
			}
		}
	}

	// Collect anti-loop route exclusions: VPN server IP(s) + local physical LAN subnet.
	var vpnServers []string
	if sess != nil && sess.AnyConnect != nil && sess.AnyConnect.Server != "" {
		vpnServers = append(vpnServers, sess.AnyConnect.Server)
	}
	if profile != nil {
		for _, l := range profile.Lines {
			if l.Type == config.LineTypeVPN && l.Enabled && l.VPNServer != "" {
				vpnServers = append(vpnServers, l.VPNServer)
			}
		}
	}
	defaultIdx := 0
	if netSnap != nil {
		defaultIdx = netSnap.DefaultIndex
	}
	excludeCIDRs := append(resolveVPNExcludeCIDRs(vpnServers), detectLocalLANExcludeCIDRs(defaultIdx)...)

	tunInbound := map[string]any{
		"type":                  "tun",
		"tag":                   "tun-in",
		"interface_name":        tunInterfaceName,
		"address":               []string{tunIPv4CIDR},
		"mtu":                   tunMTU,
		"auto_route":            true,
		"strict_route":          false,
		"stack":                 "gvisor",
		"route_exclude_address": excludeCIDRs,
	}

	inbounds, _ := root["inbounds"].([]any)
	root["inbounds"] = append([]any{tunInbound}, inbounds...)

	// Bind outbound sockets to the interface captured before Wintun adds its
	// routes. The libbox platform's automatic path selection does not protect
	// those sockets from reentering Wintun on Windows.
	routeObj, _ := root["route"].(map[string]any)
	if routeObj == nil {
		routeObj = map[string]any{}
		root["route"] = routeObj
	}
	if netSnap == nil || netSnap.DefaultName == "" || strings.EqualFold(netSnap.DefaultName, tunInterfaceName) {
		return "", fmt.Errorf("TUN 模式找不到實體網路出口")
	}
	delete(routeObj, "auto_detect_interface")
	routeObj["default_interface"] = netSnap.DefaultName
	routeObj["find_process"] = true

	rawRules, _ := routeObj["rules"].([]any)
	var prefixRules []any
	var restRules []any
	for _, r := range rawRules {
		rm, ok := r.(map[string]any)
		if !ok {
			restRules = append(restRules, r)
			continue
		}
		// Drop macOS SOCKS auth_user application rules (replaced below with Windows process rules).
		if _, hasAuthUser := rm["auth_user"]; hasAuthUser {
			continue
		}
		if rm["action"] == "sniff" || rm["action"] == "hijack-dns" {
			prefixRules = append(prefixRules, rm)
			continue
		}
		restRules = append(restRules, rm)
	}

	var injected []any
	// Always keep XDial's own TUN-captured sockets on direct physical NIC to prevent loops,
	// while still letting local HTTP/SOCKS5 proxy traffic (inbound: transparent-proxy-in)
	// match normal VPN split rules (e.g. 10.0.0.0/8, 172.16.0.0/12).
	injected = append(injected, map[string]any{
		"inbound":            []string{"tun-in"},
		"process_path_regex": []string{`(?i)(?:^|[\\/])XDial(?:-console)?\.exe$`},
		"outbound":           "direct",
	})
	for _, pr := range collectActiveProcessRules(profile, sess) {
		injected = append(injected, map[string]any{
			"process_path_regex": pr.Patterns,
			"outbound":           pr.Outbound,
		})
	}

	finalRules := make([]any, 0, len(prefixRules)+len(injected)+len(restRules))
	finalRules = append(finalRules, prefixRules...)
	finalRules = append(finalRules, injected...)
	finalRules = append(finalRules, restRules...)
	routeObj["rules"] = finalRules

	out, err := json.Marshal(root)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func startLibboxSession(lb *libbox.Libbox, sess *sessionPayload, configJSON string) error {
	tsLineID := ""
	tsIdentity := ""
	if sess.Tailscale != nil {
		tsLineID = sess.Tailscale.EndpointTag
		if sess.LineRuntimeIdentities != nil {
			tsIdentity = sess.LineRuntimeIdentities[tsLineID]
		}
	}
	if sess.AnyConnect != nil {
		acIdentity := ""
		if sess.LineRuntimeIdentities != nil {
			acIdentity = sess.LineRuntimeIdentities[sess.AnyConnect.LineID]
		}
		return lb.StartResolvedWithLineRuntimes(
			sess.AnyConnect.Server,
			"",
			sess.AnyConnect.Username,
			sess.AnyConnect.Password,
			sess.AnyConnect.AllowInsecure,
			acIdentity,
			tsLineID,
			tsIdentity,
			configJSON,
		)
	}
	if tsLineID != "" {
		return lb.StartStandaloneWithTailscaleLineID(tsLineID, tsIdentity, configJSON)
	}
	return lb.StartStandalone(configJSON)
}

func prepareSwitchSession(
	lb *libbox.Libbox,
	sess *sessionPayload,
	configJSON string,
	netSnap *windowsNetworkSnapshot,
) error {
	tsLineID := ""
	tsIdentity := ""
	if sess.Tailscale != nil {
		tsLineID = sess.Tailscale.EndpointTag
		if sess.LineRuntimeIdentities != nil {
			tsIdentity = sess.LineRuntimeIdentities[tsLineID]
		}
	}
	if sess.AnyConnect != nil {
		acIdentity := ""
		if sess.LineRuntimeIdentities != nil {
			acIdentity = sess.LineRuntimeIdentities[sess.AnyConnect.LineID]
		}
		return lb.PrepareSwitchWithAnyConnectAndLineRuntimeIDs(
			sess.AnyConnect.Server,
			"",
			sess.AnyConnect.Username,
			sess.AnyConnect.Password,
			sess.AnyConnect.AllowInsecure,
			sess.AnyConnect.LineID,
			acIdentity,
			tsLineID,
			tsIdentity,
			configJSON,
			netSnap.InterfacesJSON,
			netSnap.DefaultName,
			netSnap.DefaultIndex,
		)
	}
	if tsLineID != "" {
		return lb.PrepareSwitchWithLineRuntimeIDs(
			configJSON,
			"",
			"",
			tsLineID,
			tsIdentity,
			netSnap.InterfacesJSON,
			netSnap.DefaultName,
			netSnap.DefaultIndex,
		)
	}
	return lb.PrepareSwitch(
		configJSON,
		"",
		netSnap.InterfacesJSON,
		netSnap.DefaultName,
		netSnap.DefaultIndex,
	)
}

type controllerCallback struct {
	ctrl *AppController
}

func (cb *controllerCallback) OnStatusChanged(statusJSON string) {
	if strings.TrimSpace(statusJSON) != "" {
		cb.ctrl.logf("DEBUG", "核心狀態更新: %s", statusJSON)
	}
	cb.ctrl.notifyChange()
}

func (cb *controllerCallback) OnError(code int, message string) {
	cb.ctrl.logf("ERROR", "核心錯誤 (%d): %s", code, message)
	cb.ctrl.mu.Lock()
	cb.ctrl.lastError = message
	cb.ctrl.mu.Unlock()
	cb.ctrl.notifyChange()
}

func (c *AppController) settingsPath() string {
	return filepath.Join(c.dataDir, "settings.json")
}

func (c *AppController) profilePath() string {
	return filepath.Join(c.dataDir, "profile.json")
}

func (c *AppController) loadSettings() {
	raw, err := os.ReadFile(c.settingsPath())
	if err != nil {
		return
	}
	s := defaultSettings()
	if err := json.Unmarshal(raw, &s); err == nil {
		if s.ListenPort >= 1024 && s.ListenPort <= 65535 {
			c.settings = s
		}
	}
}

func (c *AppController) saveSettingsLocked() error {
	raw, err := json.MarshalIndent(c.settings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(c.settingsPath(), raw, 0o600)
}

type savedProfileEnvelope struct {
	Source               string          `json:"source"`
	Profile              *config.Profile `json:"profile"`
	RememberedVPNLineIDs []string        `json:"remembered_vpn_line_ids,omitempty"`
}

func (c *AppController) loadSavedProfile() error {
	raw, err := os.ReadFile(c.profilePath())
	if err != nil {
		return err
	}
	var env savedProfileEnvelope
	if err := json.Unmarshal(raw, &env); err == nil && env.Profile != nil && len(env.Profile.Scenarios) > 0 {
		remembered := map[string]bool{}
		for _, id := range env.RememberedVPNLineIDs {
			if id = strings.TrimSpace(id); id != "" {
				remembered[id] = true
			}
		}
		hadUnremembered := stripUnrememberedVPNCredentials(env.Profile, remembered)
		dec, err := cloneProfileWithSecrets(env.Profile, func(stored string) (string, error) {
			plain, err := unprotectSecret(stored)
			if err != nil {
				return "", nil
			}
			return plain, nil
		})
		if err != nil {
			return err
		}
		// Prune remembered flags if credentials are empty or could not be decrypted on this machine.
		for i := range dec.Lines {
			if dec.Lines[i].Type == config.LineTypeVPN && remembered[dec.Lines[i].ID] {
				if strings.TrimSpace(dec.Lines[i].VPNUsername) == "" || strings.TrimSpace(dec.Lines[i].VPNPassword) == "" {
					dec.Lines[i].VPNUsername = ""
					dec.Lines[i].VPNPassword = ""
					delete(remembered, dec.Lines[i].ID)
					hadUnremembered = true
				}
			}
		}
		ensureProfileValidDefaults(dec)
		c.profile = dec
		c.rememberedVPN = remembered
		c.profileSource = env.Source
		if c.profileSource == "" {
			c.profileSource = "已儲存配置"
		}
		if hadUnremembered {
			_ = c.saveProfileLocked()
			c.logf("INFO", "已清理未勾選記憶或無效的本機 VPN 帳密紀錄")
		}
		return nil
	}
	p, err := config.ParseRuntimeProfile(raw)
	if err != nil {
		return err
	}
	hadVPNCreds := stripVPNCredentials(p)
	dec, err := cloneProfileWithSecrets(p, unprotectSecret)
	if err != nil {
		return err
	}
	ensureProfileValidDefaults(dec)
	c.profile = dec
	c.rememberedVPN = map[string]bool{}
	c.profileSource = "已儲存配置"
	if hadVPNCreds {
		_ = c.saveProfileLocked()
		c.logf("INFO", "已自動移除本機舊版儲存的 VPN 帳密紀錄")
	}
	return nil
}

func (c *AppController) loadBundledTemplateProfile() error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	tplPath := filepath.Join(filepath.Dir(exePath), "default-profile.json")
	raw, err := os.ReadFile(tplPath)
	if err != nil {
		return err
	}
	if err := c.ImportProfileJSON(raw, "公司預設模板 (default-profile.json)"); err != nil {
		return err
	}
	c.logf("INFO", "已自動載入隨附的公司預設模板：%s", tplPath)
	return nil
}

func (c *AppController) saveProfileLocked() error {
	if c.profile == nil {
		return nil
	}
	enc, err := cloneProfileWithSecrets(c.profile, protectSecret)
	if err != nil {
		return err
	}
	stripUnrememberedVPNCredentials(enc, c.rememberedVPN)
	var rememberedIDs []string
	for _, l := range enc.Lines {
		if l.Type == config.LineTypeVPN && c.rememberedVPN[l.ID] && l.VPNUsername != "" && l.VPNPassword != "" {
			rememberedIDs = append(rememberedIDs, l.ID)
		}
	}
	env := savedProfileEnvelope{
		Source:               c.profileSource,
		Profile:              enc,
		RememberedVPNLineIDs: rememberedIDs,
	}
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(c.profilePath(), raw, 0o600)
}

func starterProfile() *config.Profile {
	return &config.Profile{
		ID: "xdial-win-starter",
		Lines: []config.Line{
			{
				ID:      "direct",
				Name:    "直連 (Direct)",
				Type:    config.LineTypeDirect,
				Enabled: true,
			},
		},
		RuleSets: []config.RuleSet{
			{
				ID:      "local-private",
				Name:    "區域網路直連",
				Type:    config.RuleSetTypeManual,
				Enabled: true,
				CIDRs:   []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"},
			},
		},
		Scenarios: []config.Scenario{
			{
				ID:   "direct-default",
				Name: "日常直連",
				Bindings: []config.RuleBinding{
					{RuleSetID: "local-private", LineID: "direct"},
				},
				DefaultLineID: "direct",
			},
		},
		ActiveScenarioID: "direct-default",
	}
}

func ensureProfileValidDefaults(p *config.Profile) {
	if p == nil {
		return
	}
	hasDirect := false
	for _, l := range p.Lines {
		if l.ID == "direct" {
			hasDirect = true
			break
		}
	}
	if !hasDirect {
		p.Lines = append([]config.Line{{
			ID:      "direct",
			Name:    "直連 (Direct)",
			Type:    config.LineTypeDirect,
			Enabled: true,
		}}, p.Lines...)
	}
	if p.ActiveScenario() == nil && len(p.Scenarios) > 0 {
		p.ActiveScenarioID = p.Scenarios[0].ID
	}
}

func describeLine(l config.Line) string {
	switch l.Type {
	case config.LineTypeDirect:
		return "本機直連"
	case config.LineTypeVPN:
		return l.VPNServer
	case config.LineTypeTrojan:
		return fmt.Sprintf("%s:%d", l.TrojanServer, l.TrojanPort)
	case config.LineTypeShadowsocks:
		return fmt.Sprintf("%s:%d (%s)", l.SSServer, l.SSPort, l.SSMethod)
	case config.LineTypeVMess:
		return fmt.Sprintf("%s:%d", l.VMessServer, l.VMessPort)
	case config.LineTypeAnyTLS:
		return fmt.Sprintf("%s:%d", l.AnyTLSServer, l.AnyTLSPort)
	case config.LineTypeTailscale:
		if l.TailscaleExitNode != "" {
			return "Exit: " + l.TailscaleExitNode
		}
		return "Tailnet"
	case config.LineTypeSelector, config.LineTypeURLTest:
		return fmt.Sprintf("%d 個成員", len(l.GroupMembers))
	default:
		return string(l.Type)
	}
}

func describeRuleSet(r config.RuleSet) string {
	switch r.Type {
	case config.RuleSetTypeURL:
		return r.URL
	case config.RuleSetTypeManual:
		return fmt.Sprintf("%d 域名 / %d CIDR", len(r.Domains), len(r.CIDRs))
	case config.RuleSetTypeNative:
		return "sing-box 原生規則"
	case config.RuleSetTypeApplication:
		if len(r.Processes) > 0 {
			return fmt.Sprintf("進程: %s（TUN 模式生效）", strings.Join(r.Processes, ", "))
		}
		return fmt.Sprintf("%d 個應用（TUN 模式生效）", len(r.Applications))
	default:
		return string(r.Type)
	}
}

func reserveLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
