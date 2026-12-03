//go:build windows

package main

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"

	"github.com/kafeifei/xdial/core/config"
)

type VPNLineView struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Server           string   `json:"server"`
	Username         string   `json:"username"`
	HasPassword      bool     `json:"has_password"`
	Remembered       bool     `json:"remembered"`
	AllowInsecure    bool     `json:"allow_insecure"`
	Enabled          bool     `json:"enabled"`
	SplitDomains     []string `json:"split_domains,omitempty"`
	SplitCIDRs       []string `json:"split_cidrs,omitempty"`
	SplitProcesses   []string `json:"split_processes,omitempty"`
	SplitScenarioID  string   `json:"split_scenario_id,omitempty"`
	GlobalScenarioID string   `json:"global_scenario_id,omitempty"`
}

type SaveVPNRequest struct {
	ID                   string   `json:"id"`
	Name                 string   `json:"name"`
	Server               string   `json:"server"`
	Username             string   `json:"username"`
	Password             string   `json:"password"`
	Remember             bool     `json:"remember"`
	AllowInsecure        bool     `json:"allow_insecure"`
	SplitDomains         []string `json:"split_domains"`
	SplitCIDRs           []string `json:"split_cidrs"`
	SplitProcesses       []string `json:"split_processes"`
	CreateSplitScenario  bool     `json:"create_split_scenario"`
	CreateGlobalScenario bool     `json:"create_global_scenario"`
	ActivateMode         string   `json:"activate_mode"` // "", "split", "global"
	ConnectNow           bool     `json:"connect_now"`
}

type VPNLoginRequest struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Password string `json:"password"`
	Remember bool   `json:"remember"`
	Mode     string `json:"mode"` // "split" or "global"
}

var slugRe = regexp.MustCompile(`[^a-z0-9-]+`)

func makeVPNLineID(name string, existing []config.Line) string {
	base := strings.ToLower(strings.TrimSpace(name))
	base = slugRe.ReplaceAllString(base, "-")
	base = strings.Trim(base, "-")
	if base == "" {
		base = "company-vpn"
	} else if !strings.HasPrefix(base, "vpn-") && base != "company-vpn" {
		base = "vpn-" + base
	}
	taken := map[string]bool{}
	for _, l := range existing {
		taken[l.ID] = true
	}
	if !taken[base] {
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !taken[cand] {
			return cand
		}
	}
}

func vpnSplitRuleSetID(lineID string) string   { return "vpn-split-" + lineID }
func vpnProcRuleSetID(lineID string) string    { return "vpn-proc-" + lineID }
func vpnSplitScenarioID(lineID string) string  { return "sc-vpn-split-" + lineID }
func vpnGlobalScenarioID(lineID string) string { return "sc-vpn-global-" + lineID }

func cleanListEntries(raw []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, item := range raw {
		for _, part := range strings.FieldsFunc(item, func(r rune) bool {
			return r == '\n' || r == '\r' || r == ',' || r == ';'
		}) {
			s := strings.TrimSpace(part)
			if s == "" || strings.HasPrefix(s, "#") {
				continue
			}
			s = strings.TrimPrefix(s, "*.")
			s = strings.TrimPrefix(s, ".")
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func (c *AppController) buildVPNViewsLocked() []VPNLineView {
	if c.profile == nil {
		return nil
	}
	var views []VPNLineView
	for _, l := range c.profile.Lines {
		if l.Type != config.LineTypeVPN {
			continue
		}
		v := VPNLineView{
			ID:            l.ID,
			Name:          l.Name,
			Server:        l.VPNServer,
			Username:      l.VPNUsername,
			HasPassword:   l.VPNPassword != "",
			Remembered:    c.rememberedVPN[l.ID] && l.VPNUsername != "" && l.VPNPassword != "",
			AllowInsecure: l.AllowInsecure,
			Enabled:       l.Enabled,
		}
		// Look up managed split rulesets or any ruleset bound to this VPN line
		if rs := c.profile.FindRuleSet(vpnSplitRuleSetID(l.ID)); rs != nil {
			v.SplitDomains = append([]string(nil), rs.Domains...)
			v.SplitCIDRs = append([]string(nil), rs.CIDRs...)
		} else {
			for _, sc := range c.profile.Scenarios {
				for _, b := range sc.Bindings {
					if b.LineID == l.ID {
						if rs := c.profile.FindRuleSet(b.RuleSetID); rs != nil && rs.Type == config.RuleSetTypeManual {
							v.SplitDomains = append(v.SplitDomains, rs.Domains...)
							v.SplitCIDRs = append(v.SplitCIDRs, rs.CIDRs...)
						}
					}
				}
			}
		}
		if prs := c.profile.FindRuleSet(vpnProcRuleSetID(l.ID)); prs != nil {
			v.SplitProcesses = append([]string(nil), prs.Processes...)
		} else {
			for _, sc := range c.profile.Scenarios {
				for _, b := range sc.Bindings {
					if b.LineID == l.ID {
						if rs := c.profile.FindRuleSet(b.RuleSetID); rs != nil && rs.Type == config.RuleSetTypeApplication {
							v.SplitProcesses = append(v.SplitProcesses, rs.Processes...)
						}
					}
				}
			}
		}
		for _, sc := range c.profile.Scenarios {
			if sc.ID == vpnSplitScenarioID(l.ID) {
				v.SplitScenarioID = sc.ID
			}
			if sc.ID == vpnGlobalScenarioID(l.ID) {
				v.GlobalScenarioID = sc.ID
			}
			// Also detect imported/custom scenarios using this VPN line
			if v.GlobalScenarioID == "" && sc.DefaultLineID == l.ID {
				v.GlobalScenarioID = sc.ID
			}
			if v.SplitScenarioID == "" && sc.DefaultLineID != l.ID {
				for _, b := range sc.Bindings {
					if b.LineID == l.ID {
						v.SplitScenarioID = sc.ID
						break
					}
				}
			}
		}
		views = append(views, v)
	}
	return views
}

func (c *AppController) SaveVPNLine(req SaveVPNRequest) error {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "公司 VPN"
	}
	server := strings.TrimSpace(req.Server)
	if server == "" {
		return errors.New("請輸入公司 VPN 伺服器位址（例如 https://vpn.example.com）")
	}
	if !strings.Contains(server, "://") {
		server = "https://" + server
	}
	username := strings.TrimSpace(req.Username)
	domains := cleanListEntries(req.SplitDomains)
	cidrs := cleanListEntries(req.SplitCIDRs)
	processes := cleanListEntries(req.SplitProcesses)
	for _, cidr := range cidrs {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("內網 IP 網段格式無效 %q（正確範例：10.0.0.0/8）", cidr)
		}
	}

	c.mu.Lock()
	if c.profile == nil {
		c.profile = starterProfile()
	}
	ensureProfileValidDefaults(c.profile)

	// Find existing line if editing
	lineID := strings.TrimSpace(req.ID)
	existingIdx := -1
	if lineID != "" {
		for i := range c.profile.Lines {
			if c.profile.Lines[i].ID == lineID {
				existingIdx = i
				break
			}
		}
	}
	if lineID == "" {
		lineID = makeVPNLineID(name, c.profile.Lines)
	}

	// VPN credentials are only persisted to disk (DPAPI-encrypted) when req.Remember is true;
	// otherwise they are held in memory only for an active connection session.
	sessionUser := ""
	sessionPass := ""
	if req.Remember {
		pw := req.Password
		if strings.TrimSpace(pw) == "" && existingIdx >= 0 &&
			c.rememberedVPN[lineID] &&
			strings.EqualFold(c.profile.Lines[existingIdx].VPNUsername, username) {
			pw = c.profile.Lines[existingIdx].VPNPassword
		}
		if username != "" && strings.TrimSpace(pw) != "" {
			sessionUser = username
			sessionPass = pw
			c.rememberedVPN[lineID] = true
		} else if req.ConnectNow {
			c.mu.Unlock()
			return errors.New("請輸入公司 AD 帳號與密碼")
		} else {
			delete(c.rememberedVPN, lineID)
		}
	} else {
		delete(c.rememberedVPN, lineID)
		if req.ConnectNow {
			if username == "" || strings.TrimSpace(req.Password) == "" {
				if c.state == StateConnected && existingIdx >= 0 &&
					strings.TrimSpace(c.profile.Lines[existingIdx].VPNUsername) != "" &&
					strings.TrimSpace(c.profile.Lines[existingIdx].VPNPassword) != "" {
					sessionUser = c.profile.Lines[existingIdx].VPNUsername
					sessionPass = c.profile.Lines[existingIdx].VPNPassword
				} else {
					c.mu.Unlock()
					return errors.New("請輸入本次連線的公司 AD 帳號與密碼")
				}
			} else {
				sessionUser = username
				sessionPass = req.Password
			}
		} else if c.state == StateConnected && existingIdx >= 0 {
			// Preserve active session credentials only while already connected so
			// live split-rule edits do not disrupt the current user's session.
			sessionUser = c.profile.Lines[existingIdx].VPNUsername
			sessionPass = c.profile.Lines[existingIdx].VPNPassword
		}
	}

	newLine := config.Line{
		ID:            lineID,
		Name:          name,
		Type:          config.LineTypeVPN,
		Enabled:       true,
		VPNServer:     server,
		VPNUsername:   sessionUser,
		VPNPassword:   sessionPass,
		AllowInsecure: req.AllowInsecure,
	}
	if existingIdx >= 0 {
		c.profile.Lines[existingIdx] = newLine
	} else {
		c.profile.Lines = append(c.profile.Lines, newLine)
	}

	// Manage split-routing RuleSets (domains/CIDRs + game/app processes)
	rsID := vpnSplitRuleSetID(lineID)
	procRSID := vpnProcRuleSetID(lineID)
	hasDomainOrCIDR := len(domains) > 0 || len(cidrs) > 0
	hasProcesses := len(processes) > 0
	if hasDomainOrCIDR {
		upsertRuleSet(c.profile, config.RuleSet{
			ID:      rsID,
			Name:    name + " 內網規則",
			Type:    config.RuleSetTypeManual,
			Enabled: true,
			Domains: domains,
			CIDRs:   cidrs,
		})
	} else {
		removeRuleSet(c.profile, rsID)
	}
	if hasProcesses {
		upsertRuleSet(c.profile, config.RuleSet{
			ID:        procRSID,
			Name:      name + " 進程規則",
			Type:      config.RuleSetTypeApplication,
			Enabled:   true,
			Processes: processes,
		})
	} else {
		removeRuleSet(c.profile, procRSID)
	}

	// Manage Split Scenario (when either domain/CIDR or process rules exist)
	splitScID := vpnSplitScenarioID(lineID)
	hasSplitRules := hasDomainOrCIDR || hasProcesses
	if req.CreateSplitScenario && hasSplitRules {
		var bindings []config.RuleBinding
		if hasProcesses {
			bindings = append(bindings, config.RuleBinding{RuleSetID: procRSID, LineID: lineID})
		}
		if hasDomainOrCIDR {
			bindings = append(bindings, config.RuleBinding{RuleSetID: rsID, LineID: lineID})
		}
		upsertScenario(c.profile, config.Scenario{
			ID:            splitScID,
			Name:          name + " · 內網與遊戲分流",
			Bindings:      bindings,
			DefaultLineID: "direct",
		})
	} else if !req.CreateSplitScenario || !hasSplitRules {
		removeScenario(c.profile, splitScID)
	}

	// Manage Global VPN Scenario
	globalScID := vpnGlobalScenarioID(lineID)
	if req.CreateGlobalScenario {
		upsertScenario(c.profile, config.Scenario{
			ID:            globalScID,
			Name:          name + " · 全域模式",
			Bindings:      nil,
			DefaultLineID: lineID,
		})
	} else {
		removeScenario(c.profile, globalScID)
	}

	// Determine target scenario if user asked to activate
	targetScenarioID := ""
	switch req.ActivateMode {
	case "split":
		if hasScenario(c.profile, splitScID) {
			targetScenarioID = splitScID
		} else if hasScenario(c.profile, globalScID) {
			targetScenarioID = globalScID
		}
	case "global":
		if hasScenario(c.profile, globalScID) {
			targetScenarioID = globalScID
		}
	}
	if targetScenarioID != "" {
		c.profile.ActiveScenarioID = targetScenarioID
	}
	ensureProfileValidDefaults(c.profile)

	if err := c.saveProfileLocked(); err != nil {
		c.mu.Unlock()
		return err
	}
	wasConnected := c.state == StateConnected
	activeScenarioID := c.profile.ActiveScenarioID
	rememberedNow := c.rememberedVPN[lineID]
	c.mu.Unlock()

	if rememberedNow {
		c.logf("INFO", "已儲存公司 VPN「%s」(%s，帳密已以本機 DPAPI 加密記住)", name, server)
	} else {
		c.logf("INFO", "已儲存公司 VPN「%s」(%s，未勾選記憶帳密)", name, server)
	}
	c.notifyChange()

	if req.ConnectNow {
		if targetScenarioID == "" {
			targetScenarioID = activeScenarioID
		}
		if wasConnected {
			return c.SwitchScenario(targetScenarioID)
		}
		return c.Connect()
	}
	if wasConnected && targetScenarioID != "" {
		return c.SwitchScenario(targetScenarioID)
	}
	return nil
}

func (c *AppController) LoginAndConnectVPN(req VPNLoginRequest) error {
	lineID := strings.TrimSpace(req.ID)
	username := strings.TrimSpace(req.Username)
	if lineID == "" {
		return errors.New("缺少 VPN 線路 ID")
	}
	if username == "" {
		return errors.New("請輸入公司 VPN 帳號")
	}

	c.mu.Lock()
	if c.profile == nil {
		c.mu.Unlock()
		return errors.New("尚未載入配置")
	}
	idx := -1
	for i := range c.profile.Lines {
		if c.profile.Lines[i].ID == lineID && c.profile.Lines[i].Type == config.LineTypeVPN {
			idx = i
			break
		}
	}
	if idx < 0 {
		c.mu.Unlock()
		return fmt.Errorf("找不到 VPN 線路 %q", lineID)
	}

	pw := req.Password
	if strings.TrimSpace(pw) == "" &&
		c.rememberedVPN[lineID] &&
		strings.EqualFold(c.profile.Lines[idx].VPNUsername, username) {
		pw = c.profile.Lines[idx].VPNPassword
	}
	if strings.TrimSpace(pw) == "" {
		c.mu.Unlock()
		return errors.New("請輸入公司 VPN 登入密碼")
	}

	c.profile.Lines[idx].VPNUsername = username
	c.profile.Lines[idx].VPNPassword = pw
	c.profile.Lines[idx].Enabled = true
	if req.Remember {
		c.rememberedVPN[lineID] = true
	} else {
		delete(c.rememberedVPN, lineID)
	}

	// Select target scenario based on mode ("split" or "global")
	targetScenarioID := ""
	splitID := vpnSplitScenarioID(lineID)
	globalID := vpnGlobalScenarioID(lineID)
	if req.Mode == "global" {
		if hasScenario(c.profile, globalID) {
			targetScenarioID = globalID
		}
	} else {
		if hasScenario(c.profile, splitID) {
			targetScenarioID = splitID
		} else if hasScenario(c.profile, globalID) {
			targetScenarioID = globalID
		}
	}
	if targetScenarioID == "" {
		// Fall back to any scenario referencing this VPN line
		for _, sc := range c.profile.Scenarios {
			if sc.DefaultLineID == lineID {
				targetScenarioID = sc.ID
				break
			}
			for _, b := range sc.Bindings {
				if b.LineID == lineID {
					targetScenarioID = sc.ID
					break
				}
			}
			if targetScenarioID != "" {
				break
			}
		}
	}
	if targetScenarioID == "" {
		c.mu.Unlock()
		return errors.New("此 VPN 尚未綁定任何場景，請先在「公司 VPN」分頁儲存場景")
	}

	c.profile.ActiveScenarioID = targetScenarioID
	wasConnected := c.state == StateConnected
	lineName := c.profile.Lines[idx].Name
	server := c.profile.Lines[idx].VPNServer
	if err := c.saveProfileLocked(); err != nil {
		c.mu.Unlock()
		return err
	}
	c.mu.Unlock()

	c.logf("INFO", "正在向公司伺服器 %s 驗證帳號 %s（%s）...", server, username, lineName)
	c.notifyChange()

	if wasConnected {
		return c.SwitchScenario(targetScenarioID)
	}
	return c.Connect()
}

func (c *AppController) ForgetVPNCredentials(lineID string) error {
	lineID = strings.TrimSpace(lineID)
	if lineID == "" {
		return errors.New("缺少 VPN 線路 ID")
	}
	c.mu.Lock()
	if c.profile == nil {
		c.mu.Unlock()
		return errors.New("尚未載入配置")
	}
	idx := -1
	for i := range c.profile.Lines {
		if c.profile.Lines[i].ID == lineID && c.profile.Lines[i].Type == config.LineTypeVPN {
			idx = i
			break
		}
	}
	if idx < 0 {
		c.mu.Unlock()
		return fmt.Errorf("找不到 VPN 線路 %q", lineID)
	}
	delete(c.rememberedVPN, lineID)
	if c.state != StateConnected && c.state != StateConnecting && c.state != StateSwitching {
		c.profile.Lines[idx].VPNUsername = ""
		c.profile.Lines[idx].VPNPassword = ""
	}
	lineName := c.profile.Lines[idx].Name
	err := c.saveProfileLocked()
	c.mu.Unlock()
	if err != nil {
		return err
	}
	c.logf("INFO", "已清除「%s」的本機記憶帳密", lineName)
	c.notifyChange()
	return nil
}

func (c *AppController) DeleteVPNLine(lineID string) error {
	lineID = strings.TrimSpace(lineID)
	if lineID == "" {
		return errors.New("缺少 VPN 線路 ID")
	}
	c.mu.Lock()
	if c.profile == nil {
		c.mu.Unlock()
		return errors.New("尚未載入配置")
	}
	found := false
	keptLines := make([]config.Line, 0, len(c.profile.Lines))
	for _, l := range c.profile.Lines {
		if l.ID == lineID && l.Type == config.LineTypeVPN {
			found = true
			continue
		}
		keptLines = append(keptLines, l)
	}
	if !found {
		c.mu.Unlock()
		return fmt.Errorf("找不到 VPN 線路 %q", lineID)
	}
	delete(c.rememberedVPN, lineID)
	c.profile.Lines = keptLines
	removeRuleSet(c.profile, vpnSplitRuleSetID(lineID))
	removeRuleSet(c.profile, vpnProcRuleSetID(lineID))
	removeScenario(c.profile, vpnSplitScenarioID(lineID))
	removeScenario(c.profile, vpnGlobalScenarioID(lineID))

	// Clean any remaining scenario bindings referencing this line
	for i := range c.profile.Scenarios {
		sc := &c.profile.Scenarios[i]
		kept := sc.Bindings[:0]
		for _, b := range sc.Bindings {
			if b.LineID != lineID {
				kept = append(kept, b)
			}
		}
		sc.Bindings = kept
		if sc.DefaultLineID == lineID {
			sc.DefaultLineID = "direct"
		}
	}
	if len(c.profile.Scenarios) == 0 {
		c.profile.Scenarios = starterProfile().Scenarios
	}
	ensureProfileValidDefaults(c.profile)
	activeScenarioID := c.profile.ActiveScenarioID
	wasConnected := c.state == StateConnected
	err := c.saveProfileLocked()
	c.mu.Unlock()
	if err != nil {
		return err
	}

	c.logf("INFO", "已刪除公司 VPN 線路：%s", lineID)
	c.notifyChange()
	if wasConnected {
		return c.SwitchScenario(activeScenarioID)
	}
	return nil
}

func hasScenario(p *config.Profile, id string) bool {
	for _, s := range p.Scenarios {
		if s.ID == id {
			return true
		}
	}
	return false
}

func upsertRuleSet(p *config.Profile, rs config.RuleSet) {
	for i := range p.RuleSets {
		if p.RuleSets[i].ID == rs.ID {
			p.RuleSets[i] = rs
			return
		}
	}
	p.RuleSets = append(p.RuleSets, rs)
}

func removeRuleSet(p *config.Profile, id string) {
	out := p.RuleSets[:0]
	for _, r := range p.RuleSets {
		if r.ID != id {
			out = append(out, r)
		}
	}
	p.RuleSets = out
}

func upsertScenario(p *config.Profile, sc config.Scenario) {
	for i := range p.Scenarios {
		if p.Scenarios[i].ID == sc.ID {
			p.Scenarios[i] = sc
			return
		}
	}
	p.Scenarios = append(p.Scenarios, sc)
}

func removeScenario(p *config.Profile, id string) {
	out := p.Scenarios[:0]
	for _, s := range p.Scenarios {
		if s.ID != id {
			out = append(out, s)
		}
	}
	p.Scenarios = out
}

func maskUsername(u string) string {
	if u == "" {
		return "（未填）"
	}
	return u
}

func boolText(v bool, yes, no string) string {
	if v {
		return yes
	}
	return no
}
