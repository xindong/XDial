package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unsafe"
)

func confirmAutomatic() bool {
	return message("自动选择场景", "优先匹配当前 Wi-Fi。未命中时，按已配置的地区规则直连 Apple 或 Cloudflare 查询出口地区。对方会看到出口 IP，不发送 Wi-Fi 名称。Windows 可能请求位置权限。\n\n此选择保存到配置库。连接中不会改变当前连接，断开并重新连接后生效。启用后，安装版可在网络变化时自动切换并重连。手动选择场景可关闭。", 0x134)
}
func automaticStatus() string {
	switch {
	case !tray.catalog.automatic:
		return "手动选择"
	case previewOnly():
		return "自动 · 仅离线模拟"
	case !tray.catalog.hasWifi && !tray.catalog.hasRegions:
		return "自动 · 未设置匹配条件"
	case wifi.status != "":
		// The Mac scene card names why this scene was chosen, also while
		// connected.
		return wifi.status
	case tray.phase != trayIdle:
		return "自动 · 已暂停"
	case !wifi.armed:
		return "重新开启自动以授权识别"
	default:
		return "正在判断所在网络…"
	}
}
func automaticMenu() {
	if tray.menu || formDraft != nil {
		return
	}
	tray.menu = true
	defer func() { tray.menu = false; refreshTray() }()
	c := tray.catalog
	choice := chooseActivation(c, pick, activationSearch)
	switch choice.op {
	case "":
		return
	case "toggle":
		if !c.automatic && !previewOnly() && !confirmAutomatic() {
			return
		}
		if err := applyChange(catalogEdit{op: "automatic", enabled: !c.automatic, autoConsent: !previewOnly()}); err != nil {
			showError(err)
			return
		}
		resetWifi()
		if !c.automatic && !previewOnly() {
			message("自动场景", "已保存偏好。可在 F9 设置匹配条件。不会自动拨号。", 0x40)
		}
		return
	case "location":
		openLocationSettings()
		return
	case "observe":
		if message("读取已连接 Wi-Fi", "仅在面板可见且断开时，每 10 秒读取一次当前 Wi-Fi 名称。Windows 可能请求位置权限。命中后保存场景，不自动连接。关闭自动、切换配置库或退出后停止。", 0x134) {
			wifi = wifiSession{armed: true}
		}
		return
	}
	lib, err := currentLibrary()
	if err != nil {
		showError(err)
		return
	}
	p, err := c.policy(lib)
	if err != nil {
		showError(err)
		return
	}
	if choice.op == "simulate" {
		fields := []formField{{Label: "模拟 Wi-Fi 名称"}, {Label: "模拟出口地区（两位字母，可留空）"}}
		if !editForm(tray.hwnd, "离线模拟", "仅模拟自动模式，输入不保存，不查询网络或切换场景。", fields) {
			return
		}
		result, err := p.pick(fields[0].Value, fields[1].Value)
		if err != nil {
			showError(err)
			return
		}
		text := "没有对应场景，保持当前选择。"
		if result.ID != "" {
			source := "Wi-Fi"
			if result.Reason == "country" {
				source = "出口地区"
			}
			text = source + " 匹配场景“" + c.sceneLabel(c.scene(result.ID)) + "”。仅模拟，未切换。"
		}
		message("模拟结果", text, 0x40)
		return
	}
	sc := choice.scene
	var names, codes []string
	for _, s := range p.scenes {
		if s.ID == sc.id {
			names = s.MatchSSIDs
		}
	}
	for code, id := range p.regions {
		if id == sc.id {
			codes = append(codes, code)
		}
	}
	slices.Sort(codes)
	fields := []formField{{Label: "Wi-Fi 名称（每行一个，区分大小写）", Value: strings.Join(names, "\r\n"), Multiline: true}, {Label: "地区（两位字母，逗号分隔，* 表示其他）", Value: strings.Join(codes, ", ")}}
	for editForm(tray.hwnd, "匹配条件 · "+c.sceneLabel(sc), "Wi-Fi 优先。地区目前仅供离线模拟。清空并保存可解除关联。", fields) {
		if tray.quitting || tray.catalog.revision != c.revision {
			showError(errChanged)
			return
		}
		err := applyChange(catalogEdit{op: "activation", id: sc.id, ssids: fields[0].Value, regions: fields[1].Value})
		if err == nil {
			return
		}
		showError(err)
		if errors.Is(err, errChanged) {
			reloadCatalog()
			return
		}
		if errors.Is(err, errLocked) {
			return
		}
	}
}

func activationSearch(query string) string {
	fields := []formField{{Label: "场景名称或来源", Value: query}}
	if actionForm(tray.hwnd, "搜索自动场景", "用空格分隔关键词，不搜索 Wi-Fi 名称。", fields, "搜索") {
		return strings.TrimSpace(fields[0].Value)
	}
	return query
}

func chooseActivation(c catalog, menu func([]menuItem) int, search func(string) string) sceneChoice {
	phase, sample := tray.phase, previewOnly()
	current := func() bool {
		return !tray.quitting && c.revision == tray.catalog.revision && phase == tray.phase && sample == previewOnly()
	}
	locked := !tray.canStart() || c.active == ""
	toggleLocked := !tray.canEdit() || c.active == ""
	toggle := "开启自动场景"
	if c.automatic {
		toggle = "关闭自动场景"
	}
	var all []memberChoice
	conflicts := map[string]bool{}
	for i, sc := range c.scenes {
		all = append(all, memberChoice{sc.id, c.sceneLabel(sc), i + 1})
		if sc.activation.conflicts > 0 {
			conflicts[sc.id] = true
		}
	}
	query, only := "", false
	for current() {
		rows := filterMembers(all, query, conflicts, only)
		items := []menuItem{
			{title: automaticStatus(), disabled: true},
			{title: toggle, checked: c.automatic, disabled: toggleLocked},
			{title: "本次打开期间读取已连接 Wi-Fi…", disabled: locked || sample || !c.automatic || !c.hasWifi || wifi.armed || phase != trayIdle},
			{title: "离线模拟匹配…", disabled: len(all) == 0},
			{title: fmt.Sprintf("搜索场景…（%d/%d）", len(rows), len(all)), disabled: len(all) == 0},
			{title: "清除搜索", disabled: query == ""},
			{title: fmt.Sprintf("仅看重复条件（%d 个场景）", len(conflicts)), checked: only, disabled: len(conflicts) == 0},
			{title: "开启 Wi-Fi 名称读取（Windows 定位设置）…", disabled: !wifi.denied}, {},
		}
		start := len(items)
		for _, row := range rows {
			sc := c.scenes[row.ordinal-1]
			items = append(items, menuItem{title: fmt.Sprintf("%d. %s · %s", row.ordinal, row.label, sc.activation.label()), checked: row.id == c.active, disabled: locked || c.mappings[row.id].remote})
		}
		if len(rows) == 0 {
			items = append(items, menuItem{title: "没有匹配的场景", disabled: true})
		}
		i := menu(items)
		if !current() || i < 0 || i >= len(items) || items[i].disabled || items[i].title == "" {
			break
		}
		if i >= start {
			return sceneChoice{"edit", c.scenes[rows[i-start].ordinal-1]}
		}
		switch i {
		case 1:
			return sceneChoice{op: "toggle"}
		case 2:
			return sceneChoice{op: "observe"}
		case 3:
			return sceneChoice{op: "simulate"}
		case 4:
			query = search(query)
		case 5:
			query = ""
		case 6:
			only = !only
		case 7:
			return sceneChoice{op: "location"}
		}
	}
	return sceneChoice{}
}

// Windows 11 shows the Wi-Fi name to desktop apps only with location access.
// Open the page and let the user decide. Nothing is changed here.
func openLocationSettings() {
	if !message("读取 Wi-Fi 名称", "Windows 只在开启定位服务并允许桌面应用访问位置时，才向 XDial 提供当前 Wi-Fi 名称。未开启时会按网络出口地区选择场景，在公司有线网络或读不到名称时无法区分公司与内地。\n\n是否打开 Windows 定位设置？", 0x24) {
		return
	}
	shell32.NewProc("ShellExecuteW").Call(0, uintptr(unsafe.Pointer(wide("open"))), uintptr(unsafe.Pointer(wide("ms-settings:privacy-location"))), 0, 0, 1)
	resetWifi()
}
