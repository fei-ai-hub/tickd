package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"tickd/internal/model"
)

const (
	httpResponseLogBytes = 64 << 10
	httpDialTimeout      = 10 * time.Second
	maxRedirects         = 5
)

var errHTTPPolicy = errors.New("http policy violation")

// HTTPExecutor performs an HTTP request and records a compact transcript.
type HTTPExecutor struct {
	AllowedHosts []string
}

// Execute implements Executor.
func (e *HTTPExecutor) Execute(ctx context.Context, snapshot model.RunSnapshot, log io.Writer) Result {
	parsed, err := ParseConfig(model.TaskTypeHTTP, snapshot.Config)
	if err != nil {
		return Result{Err: err}
	}
	cfg := parsed.(HTTPConfig)

	rawURL, err := ExpandEnvRefs(cfg.URL, lookupHTTPEnv)
	if err != nil {
		return Result{Err: err}
	}
	headers, err := ExpandEnvMap(cfg.Headers, lookupHTTPEnv)
	if err != nil {
		return Result{Err: err}
	}
	body, err := ExpandEnvRefs(cfg.Body, lookupHTTPEnv)
	if err != nil {
		return Result{Err: err}
	}
	if err := validateURL(rawURL, e.AllowedHosts); err != nil {
		return Result{Err: err}
	}
	u, _ := url.Parse(rawURL)

	method := strings.ToUpper(strings.TrimSpace(cfg.Method))
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return Result{Err: fmt.Errorf("build http request failed")}
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "tickd/0.1")
	}

	dialer := &net.Dialer{Timeout: httpDialTimeout, KeepAlive: 30 * time.Second}
	if !cfg.AllowPrivateNetworks {
		dialer.Control = func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				host = address
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("%w: refusing to dial unresolved address %q", errHTTPPolicy, host)
			}
			if isDeniedIP(ip) {
				return fmt.Errorf("%w: refusing to connect to private or reserved address %s", errHTTPPolicy, ip)
			}
			return nil
		}
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   httpDialTimeout,
		ExpectContinueTimeout: time.Second,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return checkHTTPRedirect(req, via, cfg.FollowRedirects, e.AllowedHosts)
	}

	fmt.Fprintf(log, "[tickd] http request %s %s\n", method, safeURL(u))
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errHTTPPolicy) {
			return Result{Err: sanitizeHTTPError(err, u), Retryable: false}
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Result{Err: err, Retryable: true}
		}
		return Result{Err: sanitizeHTTPError(err, u), Retryable: true}
	}
	defer resp.Body.Close()

	status := resp.StatusCode
	fmt.Fprintf(log, "[tickd] http response status=%d duration_ms=%d\n", status, time.Since(start).Milliseconds())

	limited := io.LimitReader(resp.Body, httpResponseLogBytes+1)
	data, readErr := io.ReadAll(limited)
	if readErr != nil {
		return Result{HTTPStatus: &status, Retryable: true, Err: fmt.Errorf("read response body: %w", readErr)}
	}
	truncated := len(data) > httpResponseLogBytes
	if truncated {
		data = data[:httpResponseLogBytes]
	}
	if len(data) > 0 {
		_, _ = log.Write(data)
		if data[len(data)-1] != '\n' {
			_, _ = io.WriteString(log, "\n")
		}
	}
	if truncated {
		fmt.Fprintf(log, "[tickd] response body truncated at %d bytes\n", httpResponseLogBytes)
	}

	if !expectedStatus(status, cfg.ExpectedStatus) {
		retryable := status == http.StatusTooManyRequests || status >= 500
		return Result{
			HTTPStatus: &status,
			Retryable:  retryable,
			Err:        fmt.Errorf("unexpected http status %d", status),
		}
	}
	return Result{HTTPStatus: &status}
}

func checkHTTPRedirect(req *http.Request, via []*http.Request, follow bool, allowedHosts []string) error {
	if !follow {
		return http.ErrUseLastResponse
	}
	if len(via) > maxRedirects {
		return fmt.Errorf("%w: stopped after %d redirects", errHTTPPolicy, maxRedirects)
	}
	if len(via) == 0 {
		return fmt.Errorf("%w: redirect without previous request", errHTTPPolicy)
	}
	previous := via[len(via)-1].URL
	if previous.Scheme == "https" && req.URL.Scheme == "http" {
		return fmt.Errorf("%w: refusing https to http redirect", errHTTPPolicy)
	}
	if !strings.EqualFold(previous.Host, req.URL.Host) {
		return fmt.Errorf("%w: refusing cross-host redirect", errHTTPPolicy)
	}
	if err := validateURL(req.URL.String(), allowedHosts); err != nil {
		return fmt.Errorf("%w: %v", errHTTPPolicy, err)
	}
	return nil
}

func lookupHTTPEnv(name string) (string, bool) {
	if strings.HasPrefix(name, "TICKD_") {
		return "", false
	}
	return os.LookupEnv(name)
}

func expectedStatus(status int, expected []int) bool {
	if len(expected) == 0 {
		return status >= 200 && status <= 299
	}
	for _, code := range expected {
		if status == code {
			return true
		}
	}
	return false
}

func safeURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// sanitizeHTTPError removes the full request URL (including path and query)
// from transport errors before they are stored or logged.
func sanitizeHTTPError(err error, u *url.URL) error {
	host := ""
	if u != nil {
		host = u.Host
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		return fmt.Errorf("http request to %s failed: %w", host, uerr.Err)
	}
	return fmt.Errorf("http request to %s failed", host)
}

var deniedCIDRs = mustCIDRs(
	"0.0.0.0/8",       // "this network"; some stacks route it to localhost
	"100.64.0.0/10",   // carrier-grade NAT
	"192.0.0.0/24",    // IETF protocol assignments
	"192.0.2.0/24",    // TEST-NET-1
	"192.88.99.0/24",  // 6to4 relay anycast
	"198.18.0.0/15",   // benchmarking
	"198.51.100.0/24", // TEST-NET-2
	"203.0.113.0/24",  // TEST-NET-3
	"240.0.0.0/4",     // reserved
	"::/96",           // IPv4-compatible IPv6
	"64:ff9b::/96",    // NAT64
	"64:ff9b:1::/48",  // local-use NAT64
	"100::/64",        // discard-only
	"2001::/32",       // Teredo
	"2001:2::/48",     // benchmarking
	"2001:db8::/32",   // documentation
	"2001:10::/28",    // ORCHID
	"2001:20::/28",    // ORCHIDv2
	"2002::/16",       // 6to4
	"fec0::/10",       // deprecated site-local
)

func mustCIDRs(raw ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(raw))
	for _, entry := range raw {
		_, network, err := net.ParseCIDR(entry)
		if err != nil {
			panic(err)
		}
		out = append(out, network)
	}
	return out
}

func isDeniedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	for _, network := range deniedCIDRs {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}
