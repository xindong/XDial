package subscription

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

type strictLookupFunc func(context.Context, string, string) ([]netip.Addr, error)
type strictDialFunc func(context.Context, string, string) (net.Conn, error)

var carrierGradeNAT = netip.MustParsePrefix("100.64.0.0/10")

var strictRemoteHTTPClient = newStrictRemoteHTTPClient()

func newStrictRemoteHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// 严格链路必须直接校验并拨目标地址；经过环境代理会把校验对象变成代理本身。
	transport.Proxy = nil
	transport.DialContext = newStrictDialContext(
		net.DefaultResolver.LookupNetIP,
		(&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	)
	return &http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: strictRedirectPolicy,
	}
}

func strictRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("too many redirects")
	}
	return validateStrictRemoteURL(req.URL.String())
}

func fetchStrictWithContext(ctx context.Context, rawURL string) (string, error) {
	return fetchStrictWithContextLimit(ctx, rawURL, maxRemoteContentBytes)
}

func fetchStrictWithContextLimit(ctx context.Context, rawURL string, maxBytes int64) (string, error) {
	if err := validateStrictRemoteURL(rawURL); err != nil {
		return "", err
	}
	return fetchWithClientLimit(ctx, rawURL, strictRemoteHTTPClient, maxBytes)
}

// FetchStrictBytes 给移动配置生成器复用同一套 HTTPS、逐跳重定向、DNS 全结果和
// 数值地址固定拨号边界。string 在 Go 中可无损承载任意字节，这里再转回 []byte，
// 因而同时适用于 JSON 与二进制 SRS。
func FetchStrictBytes(rawURL string, maxBytes int64) ([]byte, error) {
	return FetchStrictBytesWithNetwork(
		rawURL,
		maxBytes,
		net.DefaultResolver.LookupNetIP,
		(&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	)
}

// FetchStrictBytesWithNetwork keeps the strict URL, redirect and all-address
// validation boundary while letting a running data plane provide one exact DNS
// view and one exact outbound dialer. DNS and egress therefore cannot silently
// split across different Lines.
func FetchStrictBytesWithNetwork(
	rawURL string,
	maxBytes int64,
	lookup func(context.Context, string, string) ([]netip.Addr, error),
	dial func(context.Context, string, string) (net.Conn, error),
) ([]byte, error) {
	return FetchStrictBytesWithNetworkContext(
		context.Background(), rawURL, maxBytes, lookup, dial,
	)
}

// FetchStrictBytesWithNetworkContext is the cancellable form used by a running
// data-plane lease. Cancelling the session cancels DNS, dial and response reads.
func FetchStrictBytesWithNetworkContext(
	parent context.Context,
	rawURL string,
	maxBytes int64,
	lookup func(context.Context, string, string) ([]netip.Addr, error),
	dial func(context.Context, string, string) (net.Conn, error),
) ([]byte, error) {
	return fetchStrictBytesWithNetworkContext(parent, rawURL, maxBytes, lookup, dial, false)
}

func FetchProfileSourceBytesWithNetworkContext(parent context.Context, rawURL string, maxBytes int64, lookup func(context.Context, string, string) ([]netip.Addr, error), dial func(context.Context, string, string) (net.Conn, error)) ([]byte, error) {
	return fetchStrictBytesWithNetworkContext(parent, rawURL, maxBytes, lookup, dial, true)
}
func fetchStrictBytesWithNetworkContext(parent context.Context, rawURL string, maxBytes int64, lookup strictLookupFunc, dial strictDialFunc, source bool) ([]byte, error) {
	if lookup == nil || dial == nil {
		return nil, fmt.Errorf("remote network path is unavailable")
	}
	if parent == nil {
		parent = context.Background()
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = newStrictDialContext(lookup, dial)
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: strictRedirectPolicy,
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := strictRedirectPolicy(req, via); err != nil {
			return err
		}
		return ValidateProfileSourceURL(req.URL.String())
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if err := validateStrictRemoteURL(rawURL); err != nil {
		return nil, err
	}
	if err := ValidateProfileSourceURL(rawURL); err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		return nil, fmt.Errorf("remote content exceeds allowed size")
	}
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
		return nil, fmt.Errorf("remote fetch failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("remote content exceeds allowed size")
	}
	content := string(body)
	return []byte(content), nil
}

func validateStrictRemoteURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return fmt.Errorf("remote address must use HTTPS")
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return fmt.Errorf("remote address is not allowed")
	}
	if ip, err := netip.ParseAddr(host); err == nil && forbiddenRemoteIP(ip) {
		return fmt.Errorf("remote address is not allowed")
	}
	return nil
}

func newStrictDialContext(lookup strictLookupFunc, dial strictDialFunc) strictDialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("remote address is invalid")
		}
		addresses, err := lookup(ctx, "ip", host)
		if err != nil || len(addresses) == 0 {
			return nil, fmt.Errorf("remote host could not be resolved")
		}

		for _, address := range addresses {
			if forbiddenRemoteIP(address) {
				return nil, fmt.Errorf("remote address is not allowed")
			}
		}

		var lastError error
		for _, resolved := range addresses {
			resolved = resolved.Unmap()
			if strings.HasSuffix(network, "4") && !resolved.Is4() {
				continue
			}
			if strings.HasSuffix(network, "6") && !resolved.Is6() {
				continue
			}
			connection, dialError := dial(ctx, network, net.JoinHostPort(resolved.String(), port))
			if dialError == nil {
				return connection, nil
			}
			lastError = dialError
		}
		if lastError != nil {
			return nil, fmt.Errorf("remote host could not be reached")
		}
		return nil, fmt.Errorf("remote host has no compatible address")
	}
}

func forbiddenRemoteIP(address netip.Addr) bool {
	address = address.Unmap()
	return !address.IsValid() || !address.IsGlobalUnicast() || address.IsPrivate() || carrierGradeNAT.Contains(address)
}

// ValidateProfileSourceURL bounds the source declaration before any network IO.
// Query tokens are allowed but must remain in encrypted host storage.
func ValidateProfileSourceURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || len(rawURL) > 4096 || parsed.User != nil || parsed.Fragment != "" {
		return fmt.Errorf("invalid source address")
	}
	return validateStrictRemoteURL(rawURL)
}
