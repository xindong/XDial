package main

import (
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Employee updates follow the Android employee build. The packager stamps
// the HTTPS folder that holds latest.json; the manifest cannot move the
// download to another host or change the signer. The installer must carry
// the SHA-256 from the manifest and an Authenticode signature whose subject
// matches the running program. Public builds and builds without an update
// folder never check.
var updateBase string

const (
	updateChannel = "employee"
	// The channel names no engine, so a later WFP edition can use the same
	// feed and migrate Wintun installations. engine says which one a
	// release is.
	updateProduct     = "xdial-windows-employee"
	maxUpdateManifest = 32 << 10
	maxUpdateSize     = 256 << 20
	maxUpdateNotes    = 4000
	updateEvery       = 12 * time.Hour
	updateRetry       = time.Hour
	updateFirstCheck  = 2 * time.Minute
)

var errUpdateManifest = errors.New("更新信息无效")

// feedBase accepts only an HTTPS folder without credentials, query or fragment.
func feedBase(s string) (*url.URL, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.Opaque != "" || !strings.HasSuffix(u.Path, "/") || strings.Contains(u.Path, "/../") {
		return nil, false
	}
	return u, true
}

type updateManifest struct {
	DisplayBuild    int    `json:"display_build"`
	DisplayRevision int    `json:"display_revision"`
	Schema          int    `json:"schema_version"`
	Channel         string `json:"channel"`
	Product         string `json:"product"`
	Arch            string `json:"arch"`
	Engine          string `json:"engine"` // wintun or wfp
	Version         string `json:"version"`
	Build           int    `json:"build"`
	VersionCode     *int   `json:"version_code"`
	Revision        string `json:"revision"`
	Size            int64  `json:"size"`
	SHA256          string `json:"sha256"`
	URL             string `json:"url"`
	Notes           string `json:"notes"`
}

type updateRelease struct {
	version  appVersion
	engine   string
	revision string
	size     int64
	sha256   string
	url      *url.URL
	notes    string
}

func parseUpdateManifest(base *url.URL, body []byte, arch string) (updateRelease, error) {
	var m updateManifest
	if len(body) > maxUpdateManifest || json.Unmarshal(body, &m) != nil {
		return updateRelease{}, errUpdateManifest
	}
	code := m.Build
	if m.VersionCode != nil {
		// Older clients reject any build above 65535. They see a final
		// compatible build, while current clients use the full version code.
		code = *m.VersionCode
		if code <= 65535 || m.Build != 65535 {
			return updateRelease{}, errUpdateManifest
		}
	}
	v, ok := parseAppVersion(m.Version, strconv.Itoa(code))
	if m.DisplayBuild != 0 || m.DisplayRevision != 0 {
		v.display = strconv.Itoa(m.DisplayBuild) + "." + strconv.Itoa(m.DisplayRevision)
		if m.VersionCode == nil || !validDisplay(v.display) {
			return updateRelease{}, errUpdateManifest
		}
	}
	if !ok || m.Schema != 1 || m.Channel != updateChannel || m.Product != updateProduct || m.Arch != arch ||
		(m.Engine != "wintun" && m.Engine != "wfp") ||
		!lowerHex(m.Revision, 40) || !lowerHex(m.SHA256, 64) || m.Size <= 0 || m.Size > maxUpdateSize || !plainNotes(m.Notes) {
		return updateRelease{}, errUpdateManifest
	}
	u, err := url.Parse(m.URL)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, base.Host) || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" || u.Opaque != "" || !strings.HasSuffix(strings.ToLower(u.Path), ".exe") || strings.Contains(u.Path, "/../") {
		return updateRelease{}, errUpdateManifest
	}
	return updateRelease{version: v, engine: m.Engine, revision: m.Revision, size: m.Size, sha256: m.SHA256, url: u, notes: strings.TrimSpace(m.Notes)}, nil
}

func lowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Notes are shown in a message box: plain lines, nothing invisible.
func plainNotes(s string) bool {
	if len([]rune(s)) > maxUpdateNotes {
		return false
	}
	for _, c := range s {
		if c != '\n' && (unicode.IsControl(c) || unicode.Is(unicode.Cf, c)) {
			return false
		}
	}
	return true
}

// newerThan orders by build number only, like Android's versionCode.
func (r updateRelease) newerThan(v appVersion) bool { return r.version.build > v.build }

func (r updateRelease) fileName() string {
	return "XDial-Windows-Employee-" + r.version.dotted() + "-Setup.exe"
}

type updateStage int

const (
	updateIdle updateStage = iota
	updateChecking
	updateLatest
	updateFound
	updateFetching
	updateReady
	updateInstalling
	updateFailed
	updateClosed // the feed answered but is not open to this client
)

type updateState struct {
	stage   updateStage
	release updateRelease
	percent int
	checked time.Time
	path    string // the downloaded and verified installer
}

// updateSupport is why a build can or cannot update itself.
type updateSupport int

const (
	updateManual    updateSupport = iota // no feed in this build
	updatePortable                       // no adapter service to upgrade
	updateUnsigned                       // the running program carries no signature to compare
	updateAvailable                      // checks, downloads and installs
)

// updateRow is the 关于与更新 row. Wording follows the Mac and Android pages.
func updateRow(st updateState, support updateSupport) generalRow {
	r := generalRow{key: keyUpdates, name: "检查更新", act: true}
	switch support {
	case updateManual:
		return generalRow{key: keyUpdates, name: "手动更新", disabled: true, detail: "测试版不接收自动更新。直接运行同版别的新安装器即可就地升级，账号和配置会保留。"}
	case updatePortable:
		return generalRow{key: keyUpdates, name: "检查更新", disabled: true, detail: "便携版不自动更新。安装 XDial 后可自动更新。"}
	}
	switch st.stage {
	case updateChecking:
		r.name, r.act, r.disabled = "正在检查更新…", false, true
	case updateLatest:
		r.detail = tr("已经是最新版本 · 检查于 "+st.checked.Format("15:04"), "XDial is up to date · checked at "+st.checked.Format("15:04"))
	case updateFound:
		r.name, r.state = tr("立即更新", "Update Now"), st.release.version.label()
		r.detail = tr("XDial 服务将断开连接并自动更新，保留账号和配置。", "The XDial service disconnects and updates automatically. Your data stays intact.")
	case updateFetching:
		r.name, r.act, r.disabled = "正在下载更新…", false, true
		p := min(100, max(0, st.percent))
		r.progress = &p
		r.state = strconv.Itoa(p) + "%"
		if p == 100 {
			r.name = tr("正在验证更新…", "Verifying update…")
		}
	case updateReady:
		r.name, r.state = tr("重试安装", "Retry Installation"), st.release.version.label()
		r.detail = tr("已验证签名。XDial 服务将负责更新并自动重启。", "Signature verified. The XDial service will update and restart automatically.")
	case updateInstalling:
		r.name, r.act, r.disabled = tr("正在安装更新…", "Installing update…"), false, true
		r.detail = tr("XDial 服务正在替换程序并重启，完成后会自动打开。", "The XDial service is replacing the program and restarting it. XDial will reopen automatically.")
	case updateFailed:
		r.detail = "暂时无法检查更新，请稍后重试。"
	case updateClosed:
		r.detail = "更新渠道暂未开放，稍后会自动重试。"
	default:
		r.detail = "每 12 小时自动检查一次，发现新版本时会通知。"
	}
	if support == updateUnsigned && (st.stage == updateFound || st.stage == updateReady) {
		r.name, r.act, r.disabled = "需要手动安装", false, true
		r.detail = tr("新版本 "+st.release.version.label()+" 可用。当前版本未签名，请手动运行新的安装器一次，之后即可自动更新。",
			"Version "+st.release.version.label()+" is available. This build is unsigned: run the new installer once by hand; later updates install automatically.")
	}
	return r
}

// dialogAccepted reports whether a MessageBox result means the user agreed:
// IDOK (1) for OK/Cancel boxes, IDYES (6) for Yes/No boxes. Before this, an
// OK/Cancel box treated OK as Cancel, so 安装更新 did nothing.
func dialogAccepted(r uintptr) bool { return r == 1 || r == 6 }

// The helper accepts only a newer build, its revision and its file metadata.
func updateArguments(args []string, current appVersion) (updateRelease, bool) {
	if len(args) != 5 && len(args) != 6 {
		return updateRelease{}, false
	}
	v, ok := parseAppVersion(args[0], args[1])
	if len(args) == 6 {
		if !validDisplay(args[5]) {
			return updateRelease{}, false
		}
		v.display = args[5]
	}
	size, err := strconv.ParseInt(args[3], 10, 64)
	if !ok || v.build <= current.build || !lowerHex(args[2], 40) || err != nil || size <= 0 || size > maxUpdateSize || !lowerHex(args[4], 64) {
		return updateRelease{}, false
	}
	return updateRelease{version: v, revision: args[2], size: size, sha256: args[4]}, true
}
func matchesInstallation(f installFacts, v appVersion, rev string) bool {
	// A silent upgrade launched by a pre-version_code tray must expose
	// 65535 to its original restart helper. Still require the exact revision.
	expected := v.dotted()
	if v.display != "" {
		expected = v.label()
	}
	matches := f.version == expected || (v.build > 65535 && f.version == v.name+".65535")
	return lowerHex(rev, 40) && matches && f.build == "Employee-"+rev[:7]
}
