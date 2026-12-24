package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/windowsdesktop"
)

// Retain only the display fields in the tray. Neither the profile nor the
// account fields belong in menu state, errors or the child command line.
type lineRow struct {
	standalone                                       bool
	id, name, source, server                         string
	kind                                             config.LineType
	enabled, insecure, protected, remote, emptyGroup bool
	refs, sourceOrdinal                              int
}
type sceneRow struct {
	subscriptionDefault        bool
	activation                 activationSummary
	id, name, defaultID, vpnID string
	bindings                   int
	// routed is set when any traffic can leave through a line other than
	// direct. A scene without it needs no connection at all.
	routed bool
	// icon is the saved Mac icon key ("" is automatic); autoIcon is the
	// automatic match for the name and saved Wi-Fi names.
	icon, autoIcon string
}
type sourceRow struct {
	ID, Name     string
	Lines, Rules int
	Remote       bool
}

type catalog struct {
	sources                                     []sourceRow
	editorID                                    string
	automatic, hasWifi, hasRegions, autoConsent bool
	routingCatalog
	lineUses     map[string][]lineUse
	lines        []lineRow
	scenes       []sceneRow
	active       string
	revision     [32]byte
	remoteEditor bool
	editor       string
}

func (c catalog) scene(id string) sceneRow {
	for _, s := range c.scenes {
		if s.id == id {
			return s
		}
	}
	return sceneRow{}
}
func (c catalog) line(id string) lineRow {
	for _, l := range c.lines {
		if l.id == id {
			return l
		}
	}
	return lineRow{}
}
func (c catalog) selected() lineRow { return c.line(c.scene(c.active).vpnID) }
func (l lineRow) usable() bool {
	return l.kind == config.LineTypeVPN && l.enabled && !l.insecure && l.server != ""
}
func (l lineRow) label() string {
	state := string(l.kind)
	if l.kind == config.LineTypeVPN {
		state = "VPN"
	}
	if !l.enabled {
		state += " · 已停用"
	} else if l.emptyGroup {
		state += " · 空组"
	} else if l.insecure {
		state += " · 证书不安全"
	}
	if l.source != "" {
		state += " · " + l.source
	}
	return l.name + " · " + state
}
func safeLabel(v string) string {
	v = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.TrimSpace(v))
	if v == "" {
		return "未命名"
	}
	return v
}

var errLibrary = errors.New("无法读取配置库，请检查目录及访问权限")
var errChanged = errors.New("配置已被其他窗口更新，请刷新后再操作")
var errLocked = errors.New("请在断开后修改配置")

func projectLibrary(lib string) (catalog, error) {
	raw, e := config.ProfileLibraryRuntime(lib)
	if e != nil {
		return catalog{}, errLibrary
	}
	p, e := config.ParseProfile([]byte(raw))
	if e != nil {
		return catalog{}, errLibrary
	}
	summary, e := config.ProfileLibrarySummary(lib)
	var doc struct {
		Editing string `json:"editing_id"`
		Sources []sourceRow
	}
	if e != nil || json.Unmarshal([]byte(summary), &doc) != nil {
		return catalog{}, errLibrary
	}
	type numberedSource struct {
		sourceRow
		ordinal int
	}
	owners := map[string]numberedSource{}
	for i, v := range doc.Sources {
		doc.Sources[i].Name = safeLabel(v.Name)
		owners[v.ID] = numberedSource{doc.Sources[i], i + 1}
	}
	c := catalog{sources: doc.Sources, editorID: doc.Editing, active: p.ActiveScenarioID, revision: sha256.Sum256([]byte(lib)), editor: safeLabel(owners[doc.Editing].Name), remoteEditor: owners[doc.Editing].Remote}
	var src editSources
	if json.Unmarshal([]byte(lib), &src) != nil {
		return catalog{}, errLibrary
	}
	c.projectRouting(src, p)
	c.autoConsent = src.RuntimeMetadata.AutoConsent
	summaries := activationSummaries(p.Scenarios, src.RuntimeMetadata.Regions)
	for _, sc := range p.Scenarios {
		row := sceneRow{subscriptionDefault: sc.DefaultSubscriptionID != "", activation: summaries[sc.ID], id: sc.ID, name: safeLabel(sc.Name), defaultID: sc.DefaultLineID, bindings: len(sc.Bindings), icon: sc.Icon, autoIcon: automaticSceneIcon(sc.Name, sc.MatchSSIDs).id}
		// Match the same selection order as the worker, including VPN bindings.
		single := *p
		single.Scenarios = []config.Scenario{sc}
		single.ActiveScenarioID = sc.ID
		if v := single.ActiveVPNLine(); v != nil {
			row.vpnID = v.ID
		}
		row.routed = sc.DefaultSubscriptionID != "" || (sc.DefaultLineID != "" && sc.DefaultLineID != "direct")
		for _, b := range sc.Bindings {
			row.routed = row.routed || b.SubscriptionID != "" || (b.LineID != "" && b.LineID != "direct")
		}
		c.hasRegions = c.hasRegions || row.activation.regions > 0
		c.hasWifi = c.hasWifi || row.activation.wifi > 0
		c.scenes = append(c.scenes, row)
	}
	for _, l := range p.Lines {
		row := lineRow{standalone: standaloneCandidate(&l), id: l.ID, name: safeLabel(l.Name), kind: l.Type, enabled: l.Enabled, emptyGroup: l.IsGroup() && len(l.GroupMembers) == 0, insecure: l.AllowInsecure, protected: l.VPNUsername != "" || l.VPNPassword != "", refs: len(c.lineUses[l.ID])}
		ownerID := l.IdentityProfileID
		// Global groups use the library source link, never the editing profile.
		if l.IsGroup() {
			ownerID = src.GroupSources[l.ID].ProfileID
		}
		if owner, ok := owners[ownerID]; ok && ownerID != "" {
			row.source, row.sourceOrdinal = owner.Name, owner.ordinal
			row.remote = owner.Remote
		}
		if l.Type == config.LineTypeVPN && validVPNServer(l.VPNServer) {
			row.server = l.VPNServer
		}
		c.lines = append(c.lines, row)
	}
	return c, nil
}
func (c catalog) checkSnapshot(lib string) error {
	if c.revision != sha256.Sum256([]byte(lib)) {
		return errChanged
	}
	return nil
}
func (c catalog) commit(store *windowsdesktop.Store, change catalogEdit, view trayView) (catalog, error) {
	if !view.canEdit() {
		return c, errLocked
	}
	lib, e := store.Text()
	if e != nil {
		return c, errLibrary
	}
	if e = c.checkSnapshot(lib); e != nil {
		return c, e
	}
	next, e := editLibrary(lib, change)
	if e != nil {
		return c, e
	}
	updated, e := projectLibrary(next)
	if e != nil {
		return c, e
	}
	if e = liveEditAllowed(c, updated, view, change); e != nil {
		return c, e
	}
	if next != lib {
		if e = store.Save(next); e != nil {
			if errors.Is(e, windowsdesktop.ErrConflict) {
				return c, errChanged
			}
			return c, errors.New("保存失败，原配置未替换")
		}
	}
	return updated, nil
}

func sampleLibrary() (string, error) {
	return config.NewProfileLibrary(`{
 "lines":[{"id":"example-vpn","name":"示例 VPN","type":"vpn","enabled":true,"vpn_server":"vpn.example.invalid"},
 {"id":"sample-a","name":"示例线路 A","type":"trojan","enabled":true},
 {"id":"sample-b","name":"示例线路 B","type":"trojan","enabled":true}],
 "rule_sets":[{"id":"sites","name":"示例域名","type":"manual","enabled":true,"domains":["example.invalid"]},
 {"id":"hosts","name":"示例网段","type":"manual","enabled":true,"cidrs":["192.0.2.0/24"]}],
 "scenarios":[{"id":"office","name":"办公网络","default_line_id":"example-vpn","bindings":[{"rule_set_id":"sites","line_id":"direct"}]},{"id":"direct-scene","name":"本地直连","default_line_id":"direct"}],
 "active_scenario_id":"office"}`)
}

// Bind the ready/stop events to the selected scenario and endpoint. The worker
// must reject a concurrent selection change before resolving or prompting.
// Never use a credential or a profile digest in a public kernel object name.
func (c catalog) signalID(nonce string) string {
	line := c.selected()
	data, _ := json.Marshal([]string{nonce, c.active, line.id, line.server})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Only counts are displayed. The core preview also holds the full draft and
// must stay local until the user explicitly confirms the import.
type importCounts struct{ Lines, Rules, Scenarios, Warnings int }

func previewLocal(lib, name string, raw []byte) (string, importCounts, error) {
	return previewSource(lib, name, raw, "")
}

func previewSource(lib, name string, raw []byte, id string) (string, importCounts, error) {
	var counts importCounts
	invalid := errors.New("无法导入此配置，请检查来源名称和文件格式")
	name = strings.TrimSpace(name)
	if name == "" || safeLabel(name) != name || len([]rune(name)) > 80 {
		return "", counts, invalid
	}
	updating := id != ""
	if !updating {
		var err error
		id, err = config.NewProfileSourceID()
		if err != nil {
			return "", counts, invalid
		}
	}
	p, e := config.ImportProfileDocument(raw, id)
	if e != nil {
		return "", counts, invalid
	}
	// Do not introduce stored VPN login fields through the import path.
	for _, l := range p.Lines {
		if l.Type == config.LineTypeVPN && (l.VPNUsername != "" || l.VPNPassword != "") {
			return "", counts, errors.New("请选择不含 VPN 用户名或密码的配置文件")
		}
	}
	data, e := json.Marshal(p)
	if e != nil {
		return "", counts, invalid
	}
	defer clear(data)
	preview, e := config.PreviewProfileLibraryImport(lib, string(data), name, id, updating)
	if e != nil || json.Unmarshal([]byte(preview), &counts) != nil {
		return "", counts, invalid
	}
	return preview, counts, nil
}

// Compare the projected library, not the document counts. Importing a source
// can remap IDs, add templates and select a scene in a previously empty library.
func importSummary(before, after catalog, name string, counts importCounts, changes string) string {
	var text strings.Builder
	action, note := "新增本地来源", "编辑来源将切换到新来源。不会发起连接。确认添加？"
	if changes != "" {
		action = "更新当前本地来源"
		note = changes + "\n保留场景、组和编辑来源，不联网。确认更新？"
	}
	fmt.Fprintf(&text, "%s · %s\n文件含线路 %d 条、规则集 %d 个、场景 %d 个。警告 %d 项。\n\n配置库（当前 → 导入后）", action, safeLabel(name), counts.Lines, counts.Rules, counts.Scenarios, counts.Warnings)
	bindings := func(c catalog) int {
		n := 0
		for _, s := range c.scenes {
			n += s.bindings
		}
		return n
	}
	fmt.Fprintf(&text, "\n场景 %d → %d　映射 %d → %d\n线路（含组）%d → %d　其中组 %d → %d\n规则集 %d → %d\n", len(before.scenes), len(after.scenes), bindings(before), bindings(after), len(before.lines), len(after.lines), len(before.groups), len(after.groups), len(before.rules), len(after.rules))
	selection := func(title, old, next string) {
		state := "保持不变"
		switch {
		case old == "" && next == "":
			state = "未选择"
		case next == "":
			state = "将清除"
		case old == "":
			state = "将选中"
		case old != next:
			state = "将改变"
		}
		fmt.Fprintf(&text, "\n%s　%s", title, state)
	}
	selection("当前场景", before.active, after.active)
	selection("单目标 VPN", before.scene(before.active).vpnID, after.scene(after.active).vpnID)
	mode := func(on bool) string {
		if on {
			return "开"
		}
		return "关"
	}
	fmt.Fprintf(&text, "\n自动选择　%s → %s\n\n%s", mode(before.automatic), mode(after.automatic), note)
	return text.String()
}

// CommitProfileLibraryPreview materializes the candidate in memory only.
// Save exactly that candidate after confirmation, subject to the store's
// independent on-disk conflict check.
func (c catalog) reviewLocalImport(store *windowsdesktop.Store, name string, raw []byte, current func() bool, confirm func(string) bool) (catalog, error) {
	return c.reviewSource(store, name, raw, false, current, confirm)
}

func (c catalog) reviewSource(store *windowsdesktop.Store, name string, raw []byte, update bool, current func() bool, confirm func(string) bool) (catalog, error) {
	if !current() {
		return c, errChanged
	}
	lib, err := store.Text()
	if err != nil || c.checkSnapshot(lib) != nil {
		return c, errChanged
	}
	id := ""
	if update {
		if c.remoteEditor || c.editorID == "" {
			return c, errUpdate
		}
		name, id = c.editor, c.editorID
	}
	preview, counts, err := previewSource(lib, name, raw, id)
	if err != nil {
		return c, err
	}
	next, err := config.CommitProfileLibraryPreview(lib, preview)
	if err != nil {
		return c, errLibrary
	}
	changes := ""
	if update {
		next, changes, err = mergeSourceUpdate(lib, next, id)
		if err != nil {
			return c, err
		}
	}
	updated, err := projectLibrary(next)
	if err != nil {
		return c, err
	}
	if !confirm(importSummary(c, updated, name, counts, changes)) {
		return c, nil
	}
	if !current() {
		return c, errChanged
	}
	if err = store.Save(next); err != nil {
		if errors.Is(err, windowsdesktop.ErrConflict) {
			return c, errChanged
		}
		return c, errors.New("保存失败，原配置未替换")
	}
	return updated, nil
}

func (c catalog) sourceChoices() []memberChoice {
	rows := make([]memberChoice, 0, len(c.sources))
	for i, s := range c.sources {
		kind := "本地"
		if s.Remote {
			kind = "订阅 · 只读"
		}
		rows = append(rows, memberChoice{s.ID, fmt.Sprintf("%s · %s · 线路 %d · 规则集 %d", s.Name, kind, s.Lines, s.Rules), i + 1})
	}
	return rows
}

// editorName labels the toolbar configuration picker.
func (c catalog) editorName() string {
	for _, s := range c.sources {
		if s.ID == c.editorID && s.Name != "" {
			return s.Name
		}
	}
	return "配置"
}
