package engine

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/subscription"
	mdns "github.com/miekg/dns"
	"github.com/sagernet/sing-box/common/srs"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/control"
	"golang.org/x/net/proxy"
)

const (
	// ruleSetFetchTimeout 单个规则集的下载超时。首连要等它，不能太长；超时只会
	// 降级不会崩，宁可放弃这条规则也不要把连接卡住。
	ruleSetFetchTimeout = 15 * time.Second
	// ruleSetPrepareBudget 整轮预取的总预算，防止多个规则集串起来把连接拖死。
	ruleSetPrepareBudget = 40 * time.Second
	// ruleSetCacheTTL 本地缓存的新鲜期，与 sing-box remote 规则集默认的
	// update_interval 一致：改由 daemon 在每次连接时按这个周期刷新。
	ruleSetCacheTTL = 24 * time.Hour
	// ruleSetMaxBytes 单个规则集大小上限，挡住填错 URL 时把磁盘写满。
	ruleSetMaxBytes = 20 << 20
	ruleSetMaxRules = 1 << 16
)

// srsMagic 是 sing-box 二进制规则集的文件头（common/srs.MagicBytes）。校验它是
// 为了挡住"HTTP 200 但内容是登录门户/错误页"——那种垃圾一旦落盘，sing-box 解析
// 本地规则集失败同样是启动期硬失败，等于把远程下载的坑原样搬到本地。
var srsMagic = []byte{0x53, 0x52, 0x53}

// prepareRuleSets 在 sing-box 启动前，把「sing-box 自己下载不了」的远程规则集
// 抓成本地文件，返回改写后的 Profile 副本；调用方持有的 profile 不被修改。
//
// 为什么必须由 daemon 代抓：remote 规则集的首次下载在 sing-box 里是硬失败——
// route/rule/rule_set_remote.go 的 StartContext 拿不到内容就返回
// "initial rule-set: ..."，router 在 StartStateStart 阶段直接 FATAL 退出，整个
// 连接崩掉。而它能用的 download_detour 只有「router 启动前就绪的 outbound」：
//
//   - 订阅节点 / 策略组 / 代理线路：可以，outbound 在 preStart 的 StartStateStart
//     就已 Start，交给 sing-box 自己下（本函数跳过这些）。
//   - vpn：不行，桌面的 vpn outbound 是本地 go-socks5 桥，sing-box 把域名原样
//     CONNECT 过去，桥用 net.ResolveIPAddr("ip", …) 走启动前 Underlay 的系统 DNS
//     解析（也可能返回 IPv6，而 VPNBridge.DialTCP 只收 IPv4），解出来的地址还可能
//     与隧道内的解析视角不一致。
//   - direct：远程规则资源可能位于 Direct 不可达的受限路径，从该路径下载会失败。
//
// daemon 这一侧没有上述限制：绑 VPN 的规则集经企业 DNS + 隧道抓，其余用启动前
// 已存在的 Underlay 抓。落盘后写成 file:// URL，
// 生成器输出 {"type":"local","path":...}，与 NE 端已有做法一致。
//
// 抓不到时只有旧缓存能保持规则可用。没有可用副本就中止启动，避免本应走规则的
// 流量静默退回场景默认出口。
type ruleSetRefreshTask struct {
	ruleSetID   string
	url         string
	format      string
	localPath   string
	fetchLineID string
	viaVPN      bool
	initial     bool
}

func prepareRuleSets(
	ctx context.Context,
	profile *config.Profile,
	cacheDir string,
	fetcher *ruleSetFetcher,
) (*config.Profile, []string, error) {
	prepared, problems, _, err := prepareRuleSetsWithRefresh(ctx, profile, cacheDir, fetcher)
	return prepared, problems, err
}

func prepareRuleSetsWithRefresh(
	ctx context.Context,
	profile *config.Profile,
	cacheDir string,
	fetcher *ruleSetFetcher,
) (*config.Profile, []string, []ruleSetRefreshTask, error) {
	expanded, err := config.ExpandRuleSetGroups(profile)
	if err != nil {
		return profile, nil, nil, err
	}
	profile = expanded
	scenario := profile.ActiveScenario()
	if scenario == nil {
		return profile, nil, nil, nil
	}
	targets := ruleSetPrefetchTargets(profile, scenario)
	if len(targets) == 0 {
		return profile, nil, nil, nil
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return profile, nil, nil, fmt.Errorf("规则集缓存目录不可用: %w", err)
	}

	prepared := cloneProfileRuleSets(profile)
	var problems []string
	var refreshTasks []ruleSetRefreshTask
	for _, target := range targets {
		ruleSet := prepared.FindRuleSet(target.ruleSetID)
		if ruleSet == nil {
			continue
		}
		if target.singBoxManaged {
			format := ruleSetFormat(ruleSet)
			localPath := ruleSetCachePath(cacheDir, ruleSet, format)
			sourceURL := ruleSet.URL
			if cachedRuleSetIsUsable(localPath, format) {
				ruleSet.Format = format
				ruleSet.URL = "file://" + localPath
				if !cachedRuleSetIsFresh(localPath) {
					refreshTasks = append(refreshTasks, ruleSetRefreshTask{
						ruleSetID: ruleSet.ID, url: sourceURL, format: format,
						localPath: localPath, fetchLineID: target.fetchLineID,
					})
				}
			} else {
				refreshTasks = append(refreshTasks, ruleSetRefreshTask{
					ruleSetID: ruleSet.ID, url: sourceURL, format: format,
					localPath: localPath, fetchLineID: target.fetchLineID, viaVPN: target.viaVPN, initial: true,
				})
			}
			continue
		}
		format := ruleSetFormat(ruleSet)
		localPath := ruleSetCachePath(cacheDir, ruleSet, format)
		if cachedRuleSetIsUsable(localPath, format) {
			sourceURL := ruleSet.URL
			ruleSet.Format = format
			ruleSet.URL = "file://" + localPath
			// An AnyConnect bridge is a single shared tunnel. A stale cache may
			// still serve as the startup snapshot, but it must not be refreshed
			// through a different active VPN line. Keeping the task out of the
			// loop prevents the refresh SOCKS route from collapsing both lines to
			// the shared "vpn" outbound and leaking the rule request via VPN A.
			vpnMatches := !target.viaVPN || fetcher.vpnLineID == target.fetchLineID
			if !cachedRuleSetIsFresh(localPath) && vpnMatches {
				refreshTasks = append(refreshTasks, ruleSetRefreshTask{
					ruleSetID: ruleSet.ID, url: sourceURL, format: format,
					localPath: localPath, fetchLineID: target.fetchLineID, viaVPN: target.viaVPN,
				})
			}
			continue
		}
		localPath, format, err := fetcher.materialize(ctx, cacheDir, ruleSet, target.viaVPN, target.fetchLineID)
		if err != nil {
			return prepared, problems, refreshTasks, fmt.Errorf("规则「%s」获取失败且没有可用缓存: %w", ruleSet.Name, err)
		}
		// 写回判定结果，生成器不必再从 file:// 路径上猜一次格式。
		ruleSet.Format = format
		ruleSet.URL = "file://" + localPath
	}
	return prepared, problems, refreshTasks, nil
}

// cloneProfileRuleSets 复制 Profile 及其 RuleSets 切片。改写只影响这次生成的
// sing-box 配置：调用方（UI / 持久化）手里的 profile 必须保持原样，否则一次
// 抓取失败会把用户的规则开关真的关掉。
func cloneProfileRuleSets(profile *config.Profile) *config.Profile {
	clone := *profile
	clone.RuleSets = append([]config.RuleSet(nil), profile.RuleSets...)
	return &clone
}

type ruleSetPrefetchTarget struct {
	ruleSetID   string
	fetchLineID string
	// viaVPN 表示该规则集的 fetch_line_id 指向 AnyConnect 线路，下载要经隧道走。
	viaVPN bool
	// singBoxManaged 表示代理类线路由 sing-box 下载。daemon 仍可 seed
	// an existing validated cache so a line-only edit does not break offline startup.
	singBoxManaged bool
}

// ruleSetPrefetchTargets 挑出必须由 daemon 代抓的 URL 规则集。
//
// 遍历顺序与 config 侧生成 rule_set 资源的顺序一致（同一规则集以第一条绑定为准），
// 保证"谁来抓"和"抓不到时停用谁"指的是同一条。
func ruleSetPrefetchTargets(profile *config.Profile, scenario *config.Scenario) []ruleSetPrefetchTarget {
	var targets []ruleSetPrefetchTarget
	seen := map[string]bool{}
	for _, binding := range scenario.Bindings {
		ruleSet := profile.FindRuleSet(binding.RuleSetID)
		if ruleSet == nil || !ruleSet.Enabled || ruleSet.Type != config.RuleSetTypeURL {
			continue
		}
		if ruleSet.URL == "" || strings.HasPrefix(ruleSet.URL, "file://") {
			continue
		}
		if seen[ruleSet.ID] {
			continue
		}
		seen[ruleSet.ID] = true

		// 规则匹配到哪条线路与规则资源从哪条线路获取是两个独立的选择。
		// 预取必须遵守 fetch_line_id，不能沿用承载用户流量的 binding.LineID。
		fetchLineID := ruleSet.EffectiveFetchLineID()
		line := config.ResolveSelectedLine(profile, fetchLineID)
		if line != nil {
			fetchLineID = line.ID
		}
		if line != nil && line.Enabled {
			switch line.Type {
			case config.LineTypeTrojan, config.LineTypeShadowsocks, config.LineTypeVMess, config.LineTypeAnyTLS:
				targets = append(targets, ruleSetPrefetchTarget{
					ruleSetID:      ruleSet.ID,
					fetchLineID:    fetchLineID,
					singBoxManaged: true,
				})
				continue
			}
		}
		if line != nil && line.Enabled && line.Type == config.LineTypeURLTest && line.IsGroup() {
			targets = append(targets, ruleSetPrefetchTarget{
				ruleSetID: ruleSet.ID, fetchLineID: fetchLineID, singBoxManaged: true,
			})
			continue
		}
		targets = append(targets, ruleSetPrefetchTarget{
			ruleSetID:   ruleSet.ID,
			fetchLineID: fetchLineID,
			viaVPN:      line != nil && line.Enabled && line.Type == config.LineTypeVPN,
		})
	}
	return targets
}

func cachedRuleSetIsUsable(localPath, format string) bool {
	content, err := os.ReadFile(localPath)
	if err != nil || len(content) == 0 || len(content) > ruleSetMaxBytes {
		return false
	}
	return validateRuleSetContent(content, format) == nil
}

func cachedRuleSetIsFresh(localPath string) bool {
	info, err := os.Stat(localPath)
	return err == nil && time.Since(info.ModTime()) < ruleSetCacheTTL
}

// ruleSetFetcher 持有两条下载路径：启动前 Underlay，以及经 AnyConnect 隧道。
type ruleSetFetcher struct {
	direct *http.Client
	strict bool
	// vpn 为 nil 表示本次连接没有 AnyConnect 隧道可用。
	vpn *http.Client
	// vpnLineID 标识 vpn 客户端实际承载的线路，避免 fetch-only VPN 误借另一条隧道。
	vpnLineID         string
	vpnDial           tunnelDialer
	vpnDNS            string
	underlayInterface string
}

// tunnelDialer 是"经 AnyConnect 隧道拨一个 IP:端口"，实现就是 VPNBridge.DialTCP。
type tunnelDialer func(ctx context.Context, addr string) (net.Conn, error)

// newRuleSetFetcher 构造下载器。bridge 为 nil（没有 VPN 线路）时只有直连路径。
func newRuleSetFetcher(bridge *VPNBridge, enterpriseDNS []string) *ruleSetFetcher {
	fetcher := &ruleSetFetcher{
		direct: &http.Client{Transport: &http.Transport{
			// 预取发生在 sing-box 起来之前，此刻系统网络就是启动前已经叠加好的
			// Underlay；XDial 不识别也不拆解其中有哪些网络产品。
			DialContext:       (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			DisableKeepAlives: true,
		}},
	}
	if bridge != nil {
		fetcher.vpnDial = bridge.DialTCP
		fetcher.vpnDNS = tunnelDNSServer(enterpriseDNS)
		transport := newTunnelTransport(bridge.DialTCP, tunnelDNSServer(enterpriseDNS))
		fetcher.vpn = &http.Client{Transport: transport}
	}
	return fetcher
}

func newStrictRuleSetFetcher(bridge *VPNBridge, enterpriseDNS []string) *ruleSetFetcher {
	fetcher := newRuleSetFetcher(bridge, enterpriseDNS)
	fetcher.strict = true
	return fetcher
}

// tunnelDNSServer 取企业 DNS 的查询地址。服务端下发的是裸 IP，补上 53 端口。
func tunnelDNSServer(enterpriseDNS []string) string {
	if len(enterpriseDNS) == 0 {
		return ""
	}
	return net.JoinHostPort(enterpriseDNS[0], "53")
}

// newTunnelTransport 让下载经 AnyConnect 隧道出去：域名先用企业 DNS 解析
// （TCP 53——桥只实现了 TCP，UDP 拨不出去），再拿解析出的 IPv4 走 dial。
// 这两步正是 sing-box 的 vpn outbound 做不到的部分（见 prepareRuleSets 注释）。
//
// dnsServer 为空时不允许退回本机解析器。把指定线路的域名交给 Underlay
// 会让解析脱离隧道，违反获取线路与解析线路一致的约束。
func newTunnelTransport(dial tunnelDialer, dnsServer string) *http.Transport {
	var resolver *net.Resolver
	if dnsServer != "" {
		resolver = &net.Resolver{
			PreferGo: true,
			// 忽略 network 参数一律给 TCP 连接：Go 的解析器按"conn 是不是
			// net.PacketConn"决定报文封装，拿到流式 conn 就走 DNS-over-TCP 分帧。
			Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dial(ctx, dnsServer)
			},
		}
	}
	return &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if net.ParseIP(host) != nil {
				return dial(ctx, addr)
			}
			if resolver == nil {
				return nil, fmt.Errorf("经隧道获取规则时没有可用的隧道内 DNS")
			}
			// 只要 IPv4：桥是纯 IPv4 的 gVisor 栈，AAAA 结果拨不出去。
			ips, err := resolver.LookupIP(ctx, "ip4", host)
			if err != nil {
				return nil, fmt.Errorf("经隧道解析 %s: %w", host, err)
			}
			var lastErr error = fmt.Errorf("%s 没有可用的 IPv4 地址", host)
			for _, ip := range ips {
				conn, dialErr := dial(ctx, net.JoinHostPort(ip.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		},
		DisableKeepAlives: true,
	}
}

// materialize 返回规则集可用的本地文件路径与格式：缓存够新就直接用，否则下载；
// 下载失败但有旧缓存时用旧的（过期的远程规则也远好过整条规则失效）。
func (f *ruleSetFetcher) materialize(
	ctx context.Context,
	cacheDir string,
	ruleSet *config.RuleSet,
	viaVPN bool,
	fetchLineID string,
) (string, string, error) {
	format := ruleSetFormat(ruleSet)
	localPath := ruleSetCachePath(cacheDir, ruleSet, format)
	if info, err := os.Stat(localPath); err == nil && info.Size() > 0 {
		if time.Since(info.ModTime()) < ruleSetCacheTTL {
			return localPath, format, nil
		}
	}

	content, err := f.download(ctx, ruleSet.URL, viaVPN, fetchLineID, format)
	if err == nil {
		err = validateRuleSetContent(content, format)
	}
	if err != nil {
		if info, statErr := os.Stat(localPath); statErr == nil && info.Size() > 0 {
			slog.Warn("rule set refresh failed, using stale cache",
				"rule_set", ruleSet.ID, "path", localPath, "err", err)
			return localPath, format, nil
		}
		return "", "", err
	}
	if err := writeRuleSetCache(localPath, content); err != nil {
		return "", "", err
	}
	slog.Info("rule set prefetched", "rule_set", ruleSet.ID, "bytes", len(content), "via_vpn", viaVPN)
	return localPath, format, nil
}

func (f *ruleSetFetcher) download(ctx context.Context, rawURL string, viaVPN bool, fetchLineID, format string) ([]byte, error) {
	if !viaVPN && fetchLineID != "direct" {
		return nil, fmt.Errorf("规则指定获取线路 %q 不支持启动前下载", fetchLineID)
	}
	client := f.direct
	if viaVPN {
		if f.vpn == nil {
			return nil, fmt.Errorf("AnyConnect 隧道不可用")
		}
		if f.vpnLineID == "" || f.vpnLineID != fetchLineID {
			return nil, fmt.Errorf("AnyConnect 隧道与规则指定线路不匹配")
		}
		client = f.vpn
	}
	if f.strict {
		fetchCtx, cancel := context.WithTimeout(ctx, ruleSetFetchTimeout)
		defer cancel()
		ctx = fetchCtx
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		lookup := net.DefaultResolver.LookupNetIP
		if !viaVPN && f.underlayInterface != "" {
			dialer.Control = control.BindToInterface(control.NewDefaultInterfaceFinder(), f.underlayInterface, -1)
			resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, address)
			}}
			lookup = resolver.LookupNetIP
		}
		dial := dialer.DialContext
		if viaVPN {
			if f.vpnDial == nil || f.vpnDNS == "" {
				return nil, fmt.Errorf("经隧道获取规则时没有可用的隧道内 DNS")
			}
			resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return f.vpnDial(ctx, f.vpnDNS)
			}}
			lookup = resolver.LookupNetIP
			dial = func(ctx context.Context, network, address string) (net.Conn, error) {
				return f.vpnDial(ctx, address)
			}
		}
		if format == "source" {
			return subscription.FetchProfileSourceBytesWithNetworkContext(ctx, rawURL, ruleSetMaxBytes, lookup, dial)
		}
		return subscription.FetchStrictBytesWithNetworkContext(ctx, rawURL, ruleSetMaxBytes, lookup, dial)
	}
	return downloadRuleSetWithClient(ctx, client, rawURL)
}

func downloadRuleSetWithClient(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, ruleSetFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, fmt.Errorf("rule set download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	content, err := io.ReadAll(io.LimitReader(resp.Body, ruleSetMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) == 0 {
		return nil, fmt.Errorf("内容为空")
	}
	if len(content) > ruleSetMaxBytes {
		return nil, fmt.Errorf("超过 %d 字节上限", ruleSetMaxBytes)
	}
	return content, nil
}

func downloadRuleSetWithRefreshClient(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	if err := subscription.ValidateProfileSourceURL(rawURL); err != nil {
		return nil, err
	}
	strictClient := *client
	strictClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("重定向次数过多")
		}
		return subscription.ValidateProfileSourceURL(req.URL.String())
	}
	return downloadRuleSetWithClient(ctx, &strictClient, rawURL)
}

// downloadRuleSetThroughProxy keeps URL validation and the all-address DNS
// boundary from subscription while forcing every connection through the
// authenticated acquisition SOCKS route. This prevents a hostname with a
// mixed DNS answer from falling back to Direct or dialing an unapproved IP.
func downloadRuleSetThroughProxy(ctx context.Context, dialer proxy.Dialer, rawURL, format string) ([]byte, error) {
	lookup := func(lookupCtx context.Context, _, host string) ([]netip.Addr, error) {
		return lookupRuleSetHostThroughProxy(lookupCtx, dialer, host)
	}
	dial := func(dialCtx context.Context, network, address string) (net.Conn, error) {
		return dialProxyContext(dialCtx, dialer, network, address)
	}
	if format == "source" {
		return subscription.FetchProfileSourceBytesWithNetworkContext(ctx, rawURL, ruleSetMaxBytes, lookup, dial)
	}
	return subscription.FetchStrictBytesWithNetworkContext(ctx, rawURL, ruleSetMaxBytes, lookup, dial)
}

func dialProxyContext(ctx context.Context, dialer proxy.Dialer, network, address string) (net.Conn, error) {
	if contextDialer, ok := dialer.(proxy.ContextDialer); ok {
		return contextDialer.DialContext(ctx, network, address)
	}
	result := make(chan struct {
		conn net.Conn
		err  error
	}, 1)
	go func() {
		conn, err := dialer.Dial(network, address)
		result <- struct {
			conn net.Conn
			err  error
		}{conn, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case outcome := <-result:
		return outcome.conn, outcome.err
	}
}

// lookupRuleSetHostThroughProxy resolves the download host through the same
// authenticated SOCKS acquisition route. The temporary sing-box session owns
// the route, so DNS packets never use the Underlay resolver during cold start.
func lookupRuleSetHostThroughProxy(ctx context.Context, dialer proxy.Dialer, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}, nil
	}
	var addresses []netip.Addr
	for _, qtype := range []uint16{mdns.TypeA, mdns.TypeAAAA} {
		msg := new(mdns.Msg)
		msg.SetQuestion(mdns.Fqdn(host), qtype)
		wire, err := msg.Pack()
		if err != nil {
			return nil, err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://1.1.1.1/dns-query", bytes.NewReader(wire))
		if err != nil {
			return nil, err
		}
		request.Host = "cloudflare-dns.com"
		request.Header.Set("Content-Type", "application/dns-message")
		request.Header.Set("Accept", "application/dns-message")
		client := &http.Client{Transport: &http.Transport{
			Proxy:           nil,
			TLSClientConfig: &tls.Config{ServerName: "cloudflare-dns.com", MinVersion: tls.VersionTLS12},
			DialContext: func(dialCtx context.Context, network, _ string) (net.Conn, error) {
				return dialProxyContext(dialCtx, dialer, network, "1.1.1.1:443")
			},
		}, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return fmt.Errorf("DNS over HTTPS redirect rejected")
		}}
		responseHTTP, err := client.Do(request)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(responseHTTP.Body, 64<<10))
		_ = responseHTTP.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if responseHTTP.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("DNS over HTTPS failed")
		}
		response := new(mdns.Msg)
		if err := response.Unpack(body); err != nil {
			return nil, err
		}
		for _, answer := range response.Answer {
			switch record := answer.(type) {
			case *mdns.A:
				addresses = append(addresses, netip.MustParseAddr(record.A.String()))
			case *mdns.AAAA:
				addresses = append(addresses, netip.MustParseAddr(record.AAAA.String()))
			}
		}
	}
	if len(addresses) == 0 {
		return nil, fmt.Errorf("remote host could not be resolved")
	}
	return addresses, nil
}

func validateRuleSetContent(content []byte, format string) error {
	var compat option.PlainRuleSetCompat
	var err error
	switch format {
	case "source":
		err = json.Unmarshal(content, &compat)
	case "binary":
		if err = validateBinaryRuleSetSize(content); err != nil {
			return err
		}
		compat, err = srs.Read(bytes.NewReader(content), false)
	default:
		return fmt.Errorf("不支持的规则集格式 %q", format)
	}
	if err != nil {
		return fmt.Errorf("内容不是完整有效的 sing-box 规则集: %w", err)
	}
	plain, err := compat.Upgrade()
	if err != nil {
		return fmt.Errorf("规则集语义无效: %w", err)
	}
	if len(plain.Rules) == 0 {
		return fmt.Errorf("规则集语义无效: 没有规则")
	}
	for _, rule := range plain.Rules {
		if !rule.IsValid() {
			return fmt.Errorf("规则集语义无效: 包含空规则")
		}
	}
	return nil
}

func validateBinaryRuleSetSize(content []byte) error {
	if len(content) < 4 {
		return fmt.Errorf("内容不是完整有效的 sing-box 规则集: 文件头不完整")
	}
	reader, err := zlib.NewReader(bytes.NewReader(content[4:]))
	if err != nil {
		return fmt.Errorf("内容不是完整有效的 sing-box 规则集: %w", err)
	}
	defer reader.Close()
	count, err := binary.ReadUvarint(bufio.NewReader(reader))
	if err != nil {
		return fmt.Errorf("内容不是完整有效的 sing-box 规则集: %w", err)
	}
	if count > ruleSetMaxRules {
		return fmt.Errorf("规则数量超过 %d 条上限", ruleSetMaxRules)
	}
	return nil
}

// writeRuleSetCache 先写临时文件再 rename：中途失败或被打断时，留在原位的是上一
// 份完整缓存，而不是半截文件——半截文件会让 sing-box 在启动期解析失败。
func writeRuleSetCache(localPath string, content []byte) error {
	tmpPath := localPath + ".tmp"
	if err := os.WriteFile(tmpPath, content, 0o600); err != nil {
		return fmt.Errorf("写入规则集缓存: %w", err)
	}
	if err := os.Rename(tmpPath, localPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("提交规则集缓存: %w", err)
	}
	return nil
}

// ruleSetCacheDirectory 返回 daemon 自己管理的规则集缓存目录。
func ruleSetCacheDirectory(statePath string) string {
	return filepath.Join(statePath, "rulesets")
}

// ruleSetCachePath 摘要里带上 URL：用户改了规则集地址就换一份缓存文件，
// 不会读到上一个地址留下的内容。
func ruleSetCachePath(cacheDir string, ruleSet *config.RuleSet, format string) string {
	digest := sha256.Sum256([]byte(ruleSet.ID + "\n" + ruleSet.URL))
	extension := ".srs"
	if format == "source" {
		extension = ".json"
	}
	return filepath.Join(cacheDir, hex.EncodeToString(digest[:12])+extension)
}

// ruleSetFormat 与 config 侧 sbResolveRuleSetFormat 同一套判定：显式 Format 优先，
// 否则看 URL 扩展名，都拿不准按 binary。
func ruleSetFormat(ruleSet *config.RuleSet) string {
	switch strings.ToLower(ruleSet.Format) {
	case "srs", "binary":
		return "binary"
	case "json", "source":
		return "source"
	}
	if parsed, err := url.Parse(ruleSet.URL); err == nil {
		switch strings.ToLower(path.Ext(parsed.Path)) {
		case ".json":
			return "source"
		case ".srs":
			return "binary"
		}
	}
	return "binary"
}
