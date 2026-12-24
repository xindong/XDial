package main

import (
	"fmt"
	"strings"
	"time"
)

type homePanel struct {
	wheel                               dialMotion
	packet, proxy, direct               bool
	expanded, details, internet, routed bool
	alias                               string
	lastSample                          time.Time
	offset                              int
	// facts is the reviewed selection of the running dial, for 连接详情.
	facts connectionFacts
	// While connected: the line alert, the lines in use and the scene's
	// rules, like the Mac popover. All are cleared on disconnect.
	health lineHealth
	lines  []liveLine
	routes []liveRoute
	rules  bool // 分流规则 is expanded
}

func (p homePanel) rows(c catalog) int {
	if !p.expanded {
		return 0
	}
	return min(4, len(c.scenes))
}

// band is the line alert under the dial header, plus its gap.
func (p homePanel) band() int {
	if p.health.alerting() {
		return bandHeight + 8
	}
	return 0
}

const bandTop, bandHeight = 215, 52

func (p homePanel) accountY(c catalog) int { return 346 + p.band() + p.rows(c)*55 }
func (p homePanel) height(c catalog) int {
	return p.footer(c) + 44 + p.detailsHeight()
}

// footer is the separator above the traffic pill.
func (p homePanel) footer(c catalog) int { return p.accountY(c) + 68 }

// hasInfo reports a connection overview to expand, like the Mac chevron.
func (p homePanel) hasInfo() bool { return len(p.lines) > 0 || len(p.routes) > 0 }

// The expanded overview: lines in use, then the 分流规则 disclosure.
const (
	lineRowHeight  = 30
	routeRowHeight = 20
	rulesHeader    = 22
)

func (p homePanel) detailsHeight() int {
	if !p.details || !p.hasInfo() {
		return 0
	}
	h := 1 + 15 + len(p.lines)*lineRowHeight + 12
	if len(p.lines) > 0 && len(p.routes) > 0 {
		h += 10
	}
	if len(p.routes) > 0 {
		h += rulesHeader
		if p.rules {
			h += len(p.routes)*routeRowHeight + 4
		}
	}
	return h
}

func (p homePanel) linesTop(c catalog) int { return p.footer(c) + 44 + 16 }
func (p homePanel) rulesTop(c catalog) int {
	y := p.linesTop(c) + len(p.lines)*lineRowHeight
	if len(p.lines) > 0 && len(p.routes) > 0 {
		y += 10
	}
	return y
}

// footerHit maps a click in the footer: "details" toggles the overview,
// "retest" retests p.lines[i], "rules" toggles 分流规则.
func (p homePanel) footerHit(c catalog, x, y int) (string, int) {
	f := p.footer(c)
	switch {
	case y < f:
		return "", 0
	case y < f+44:
		if p.hasInfo() {
			return "details", 0
		}
		return "", 0
	case p.detailsHeight() == 0:
		return "", 0
	}
	if top := p.linesTop(c); y >= top && y < top+len(p.lines)*lineRowHeight {
		i := (y - top) / lineRowHeight
		if x >= 304 && x < 340 && p.lines[i].retest {
			return "retest", i
		}
		return "", 0
	}
	if r := p.rulesTop(c); len(p.routes) > 0 && y >= r && y < r+rulesHeader {
		return "rules", 0
	}
	return "", 0
}

// bandButton is the 重新测速 button inside the alert band.
func (p homePanel) bandButton(x, y int) bool {
	return p.health.alerting() && x >= 258 && x < 336 && y >= bandTop+12 && y < bandTop+40
}

// centerX estimates where a short label starts so it sits centered in w.
func centerX(x, w, size int, label string) int {
	width := 0.
	for _, r := range uiText(label) {
		if r >= 0x2e80 {
			width += float64(size)
		} else {
			width += .56 * float64(size)
		}
	}
	return x + max(0, (w-int(width))/2)
}

func (c catalog) homeSummary(sc sceneRow) string {
	if !sc.routed {
		return "全部直连，无需连接"
	}
	var names []string
	for _, b := range c.mappings[sc.id].bindings {
		if b.line == sc.defaultID {
			continue
		}
		for _, r := range c.rules {
			if r.id == b.rule && r.enabled {
				names = append(names, r.name)
				break
			}
		}
	}
	final := c.line(sc.defaultID).name
	if final == "" {
		final = "默认线路"
	}
	final = uiText(final)
	if len(names) == 0 {
		return tr("其他流量走"+final, "Other traffic: "+final)
	}
	label := strings.Join(names[:min(2, len(names))], tr("、", ", "))
	if len(names) > 2 {
		label += tr(fmt.Sprintf("等 %d 项", len(names)), fmt.Sprintf(" and %d more", len(names)-2))
	}
	return label + tr("，其余走"+final, "; others: "+final)
}
func (p homePanel) reach(phase trayPhase) string {
	if phase != trayOnline {
		if p.proxy {
			return "未连接"
		}
		return "未接入 VPN"
	}
	if p.proxy {
		return "场景分流已启用 · 代理线路，未使用 VPN"
	}
	if p.direct {
		return "场景分流已启用 · 全部直连"
	}
	if p.packet {
		if !p.routed {
			return "场景分流已启用 · 仅接管私网 IPv4"
		}
		return "场景分流已启用 · 网关允许的 IPv4"
	}
	if !p.internet {
		return "私网走 VPN · 公网沿用系统网络"
	}
	if !p.routed {
		return "网关未开放公网路由 · 仅接入私网"
	}
	return "已接入网关允许的公网 IPv4 网段"
}
func (s *surface) homeView(p homePanel, c catalog, v trayView, title, hint, status, account, sub string, m trafficMeter, now time.Time) []panelText {
	// Reuse the dial and toolbar geometry, replace the old three-row body.
	base := s.panel(v.phase, title, hint, "", "", nil, now)
	labels := []panelText{base[0]}
	ink, soft, accent := panelInk, panelMuted, panelAccent
	text := func(x, y, w, h, size, weight int, color uint32, t string) {
		labels = append(labels, panelText{x, y, w, h, size, weight, color, t})
	}
	h := p.height(c)
	online := v.phase == trayOnline
	health := p.health
	if !online {
		health = lineHealth{}
	}
	s.round(0, 209, 360, float64(h-209), 0, solid(panelPaper))
	s.round(16, 50, 328, 157, 22, func(x, y float64) uint32 { return dialBackdrop(x, y, p.wheel) })
	s.rotary(p.wheel, health.heroTint())
	if online {
		// The Mac header: a green dot before the connection time.
		s.round(88, 13, 88, 24, 12, solid(panelBadge))
		s.circle(100, 25, 3.5, panelSuccess)
		text(107, 13, 66, 24, 13, 650, panelBadgeInk, hint)
		hint = "点按拨盘断开"
		if p.internet && !p.routed {
			hint = "仅内网 · 网关限制"
		}
	}
	text(32, 96, 166, 36, 23, 700, 0xffffff, title)
	text(32, 133, 166, 28, 13, 400, 0xe0eeef, hint)
	if health.alerting() {
		// The Mac lineHealthBand: the tint at 9% under a warning sign, the
		// summary, the failing names and 重新测速.
		tint := health.bandTint()
		s.round(16, bandTop, 328, bandHeight, 10, solid(blend(panelPaper, tint, .09)))
		text(22, bandTop+6, 22, 22, 13, 400, tint, "\ue7ba")
		text(48, bandTop+6, 206, 22, 13, 650, ink, health.summary())
		text(48, bandTop+27, 206, 18, 11, 400, soft, strings.Join(health.names, tr("、", ", ")))
		label, color := "重新测速", ink
		if health.retrying {
			label, color = "复测中…", panelDisabled
		}
		s.round(258, bandTop+12, 78, 28, 7, solid(panelEdge))
		s.round(259, bandTop+13, 76, 26, 6, solid(panelCard))
		text(centerX(259, 76, 12, label), bandTop+13, 76, 26, 12, 500, color, label)
	}
	b := p.band()
	text(17, 212+b, 118, 35, 15, 700, ink, "上网方式")
	text(259, 212+b, 40, 35, 13, 500, ink, "自动")
	fill, knob := panelSwitchOff, float64(312)
	if c.automatic {
		fill, knob = accent, 332
	}
	s.round(301, float64(219+b), 42, 21, 11, solid(fill))
	s.circle(knob, float64(229+b)+.5, 8.4, knobColor(c.automatic))
	arrow := func(x, y float64, opened bool) {
		d := 3.
		if opened {
			d = -3
		}
		s.line(x-4, y-d/2, x, y+d/2, 1.6, soft)
		s.line(x, y+d/2, x+4, y-d/2, 1.6, soft)
	}
	card := func(y, height int, name, detail string, active, user bool, glyph rune) {
		yy := float64(y)
		hh := float64(height)
		border := panelEdge
		if active {
			border = accent
		}
		s.round(16, yy, 328, hh, 15, solid(border))
		s.round(17.3, yy+1.3, 325.4, hh-2.6, 14, func(x, y float64) uint32 { return cardSurface((y - yy) / hh) })
		cy := yy + hh/2
		s.circle(44, cy, 16, panelChip)
		if user {
			s.circle(44, cy, 10, accent)
			s.circle(44, cy-3, 3.3, panelOnAccent)
			s.round(38, cy+2, 12, 5, 2.5, solid(panelOnAccent))
		} else if glyph != 0 {
			// The scene's Mac catalog icon, drawn with the icon font.
			text(28, int(cy)-16, 32, 32, 16, 400, accent, string(glyph))
		} else {
			for _, x := range []float64{37, 45} {
				for _, d := range []float64{-7, 1} {
					s.round(x, cy+d, 6, 6, 1.5, solid(accent))
				}
			}
		}
		text(69, y+height/2-22, 238, 23, 14, 650, ink, name)
		text(69, y+height/2, 238, 21, 12, 400, soft, detail)
		if active {
			s.circle(322, cy, 8, accent)
			s.line(318, cy, 321, cy+3, 1.5, panelOnAccent)
			s.line(321, cy+3, 326, cy-3, 1.5, panelOnAccent)
		}
	}
	sc := c.scene(c.active)
	if status == "" {
		status = c.homeSummary(sc)
	}
	card(249+b, 60, sc.name, status, false, false, sc.sceneIcon().glyph)
	arrow(321, float64(279+b), p.expanded)
	for i := 0; i < p.rows(c); i++ {
		row := c.scenes[(i+p.offset)%len(c.scenes)]
		card(317+b+i*55, 51, row.name, c.homeSummary(row), row.id == sc.id, false, row.sceneIcon().glyph)
	}
	y := p.accountY(c)
	text(17, y-35, 118, 34, 15, 700, ink, "账号")
	card(y, 58, account, sub, false, true, 0)
	s.line(319, float64(y+25), 323, float64(y+29), 1.6, soft)
	s.line(323, float64(y+29), 319, float64(y+33), 1.6, soft)
	y = p.footer(c)
	s.line(0, float64(y), 360, float64(y), 1, panelSeparator)
	s.round(66, float64(y+8), 228, 28, 14, solid(panelRail))
	down, up := m.rates(now)
	if !online {
		down, up = "0 B/s", "0 B/s"
	}
	text(80, y+7, 104, 30, 13, 500, soft, "↓ "+down)
	text(192, y+7, 104, 30, 13, 500, soft, "↑ "+up)
	s.line(180, float64(y+14), 180, float64(y+30), 1, panelDivider)
	if !online || !p.hasInfo() {
		return labels
	}
	arrow(324, float64(y+22), p.details)
	if p.detailsHeight() == 0 {
		return labels
	}
	s.line(0, float64(y+44), 360, float64(y+44), 1, panelSeparator)
	// Lines in use: a status dot, name, exit address, latency and a retest.
	for i, l := range p.lines {
		ly := p.linesTop(c) + i*lineRowHeight
		dot := panelSuccess
		if l.failing {
			dot = health.bandTint()
		}
		s.circle(28, float64(ly+13), 3.5, dot)
		text(38, ly, 78, 26, 13, 500, ink, l.name)
		text(118, ly, 118, 26, 12, 400, soft, l.address)
		lat := soft
		if l.failing {
			lat = health.bandTint()
		}
		text(240, ly, 64, 26, 12, 500, lat, l.latency)
		if l.retest {
			text(308, ly+1, 24, 24, 12, 400, soft, "\ue72c")
		}
	}
	if len(p.routes) == 0 {
		return labels
	}
	r := p.rulesTop(c)
	if len(p.lines) > 0 {
		s.line(24, float64(r-5), 336, float64(r-5), 1, panelSeparator)
	}
	glyph := "\ue76c" // ChevronRight
	if p.rules {
		glyph = "\ue70d" // ChevronDown
	}
	text(20, r, 16, rulesHeader, 9, 400, soft, glyph)
	text(38, r, 200, rulesHeader, 12, 400, soft, "分流规则")
	if !p.rules {
		return labels
	}
	for i, rt := range p.routes {
		ry := r + rulesHeader + i*routeRowHeight
		if rt.line == "" {
			text(38, ry, 280, routeRowHeight, 11, 400, soft, rt.rule)
			continue
		}
		text(38, ry, 130, routeRowHeight, 12, 500, ink, rt.rule)
		text(172, ry, 14, routeRowHeight, 11, 400, panelDisabled, "→")
		text(188, ry, 88, routeRowHeight, 12, 650, panelSuccess, rt.line)
		text(278, ry, 58, routeRowHeight, 11, 400, soft, rt.latency)
	}
	return labels
}
