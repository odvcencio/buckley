package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultGatewayTimeout      = 60 * time.Second
	defaultGatewayMaxBodyBytes = 16 << 20
	gatewayPlaceholderSecret   = "buckley-gateway-managed"
)

// GatewayRule allowlists an upstream host and specifies headers injected
// outside the sandbox so worker processes never hold raw credentials.
type GatewayRule struct {
	Host          string
	Scheme        string
	PathPrefixes  []string
	InjectHeaders map[string]string
	AllowLoopback bool
}

// GatewayConfig configures a local credential-injecting EgressGateway.
type GatewayConfig struct {
	Rules        []GatewayRule
	Timeout      time.Duration
	MaxBodyBytes int64
}

// EgressGateway is a loopback HTTP proxy inspired by AX Gateway that fences
// outbound hosts and injects credentials outside the sandbox boundary.
type EgressGateway struct {
	mu           sync.RWMutex
	rules        map[string]GatewayRule
	timeout      time.Duration
	maxBodyBytes int64
	listener     net.Listener
	socketPath   string
	server       *http.Server
	baseURL      string
	client       *http.Client
	closed       bool
}

var gatewayStripHeaders = []string{
	"Authorization",
	"PRIVATE-TOKEN",
	"Cookie",
	"Proxy-Authorization",
	"X-Api-Key",
	"Connection",
	"Keep-Alive",
	"Transfer-Encoding",
	"Upgrade",
	"Proxy-Connection",
	"TE",
	"Trailer",
}

var gatewayHopByHopHeaders = map[string]bool{
	"connection":          true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"upgrade":             true,
	"proxy-connection":    true,
}

func gatewayNominatedHeaders(h http.Header) map[string]bool {
	out := make(map[string]bool)
	for _, val := range h.Values("Connection") {
		for _, tok := range strings.Split(val, ",") {
			if name := strings.ToLower(strings.TrimSpace(tok)); name != "" {
				out[name] = true
			}
		}
	}
	return out
}

var gatewayCGNATPrefix = netip.MustParsePrefix("100.64.0.0/10")

// NewEgressGateway constructs a validated EgressGateway ready for Start.
func NewEgressGateway(cfg GatewayConfig) (*EgressGateway, error) {
	if len(cfg.Rules) == 0 {
		return nil, errors.New("sandbox gateway: at least one rule is required")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultGatewayTimeout
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = defaultGatewayMaxBodyBytes
	}

	rules := make(map[string]GatewayRule, len(cfg.Rules))
	for _, r := range cfg.Rules {
		host := strings.ToLower(strings.TrimSpace(r.Host))
		if host == "" {
			return nil, errors.New("sandbox gateway: rule host is required")
		}
		if strings.ContainsAny(host, "/\\ \t\r\n") {
			return nil, fmt.Errorf("sandbox gateway: invalid rule host %q", r.Host)
		}
		scheme := strings.ToLower(strings.TrimSpace(r.Scheme))
		if scheme == "" {
			scheme = "https"
		}
		if scheme != "http" && scheme != "https" {
			return nil, fmt.Errorf("sandbox gateway: unsupported scheme %q for host %q", r.Scheme, r.Host)
		}
		copiedHeaders := make(map[string]string, len(r.InjectHeaders))
		for k, v := range r.InjectHeaders {
			name := strings.TrimSpace(k)
			if name == "" || strings.ContainsAny(name, " \t\r\n:") || gatewayHopByHopHeaders[strings.ToLower(name)] {
				return nil, fmt.Errorf("sandbox gateway: invalid or hop-by-hop injected header %q", k)
			}
			if strings.ContainsAny(v, "\r\n") {
				return nil, fmt.Errorf("sandbox gateway: invalid value for injected header %q", k)
			}
			copiedHeaders[name] = v
		}
		copiedPrefixes := make([]string, 0, len(r.PathPrefixes))
		for _, p := range r.PathPrefixes {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			copiedPrefixes = append(copiedPrefixes, p)
		}
		rules[host] = GatewayRule{
			Host:          host,
			Scheme:        scheme,
			PathPrefixes:  copiedPrefixes,
			InjectHeaders: copiedHeaders,
			AllowLoopback: r.AllowLoopback,
		}
	}

	gw := &EgressGateway{
		rules:        rules,
		timeout:      timeout,
		maxBodyBytes: maxBody,
	}
	gw.client = gw.newUpstreamClient()
	return gw, nil
}

func (g *EgressGateway) newUpstreamClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("sandbox gateway: invalid dial address %q: %w", addr, err)
			}
			allowLoopback := g.hostAllowsLoopback(addr)
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("sandbox gateway: resolve %q: %w", host, err)
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("sandbox gateway: no addresses for %q", host)
			}
			for _, ipAddr := range ips {
				if err := validateGatewayIP(ipAddr.IP, allowLoopback); err != nil {
					return nil, fmt.Errorf("sandbox gateway: blocked upstream %q: %w", host, err)
				}
			}
			var lastErr error
			for _, ipAddr := range ips {
				target := net.JoinHostPort(ipAddr.IP.String(), port)
				conn, derr := dialer.DialContext(ctx, network, target)
				if derr == nil {
					return conn, nil
				}
				lastErr = derr
			}
			return nil, lastErr
		},
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        32,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   g.timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if len(via) == 0 {
				return nil
			}
			orig := via[0].URL
			if strings.EqualFold(orig.Scheme, "https") && strings.EqualFold(req.URL.Scheme, "http") {
				return fmt.Errorf("sandbox gateway: refusing insecure redirect downgrade from %s to %s", orig.Scheme, req.URL.Scheme)
			}
			rule, allowed := g.matchRule(req.URL.Host, req.URL.Path)
			if !allowed {
				return fmt.Errorf("sandbox gateway: refusing redirect to unallowlisted host %q", req.URL.Host)
			}
			if !strings.EqualFold(req.URL.Scheme, rule.Scheme) {
				return fmt.Errorf("sandbox gateway: refusing redirect to disallowed scheme %q for host %q", req.URL.Scheme, req.URL.Host)
			}
			if !strings.EqualFold(req.URL.Scheme, orig.Scheme) || !strings.EqualFold(req.URL.Host, orig.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("PRIVATE-TOKEN")
				req.Header.Del("Cookie")
				req.Header.Del("Proxy-Authorization")
				req.Header.Del("X-Api-Key")
			}
			return nil
		},
	}
}

func (g *EgressGateway) hostAllowsLoopback(addr string) bool {
	key := strings.ToLower(strings.TrimSpace(addr))
	g.mu.RLock()
	rule, ok := g.rules[key]
	if !ok {
		if h, _, err := net.SplitHostPort(key); err == nil {
			rule, ok = g.rules[h]
		}
	}
	g.mu.RUnlock()
	if !ok {
		return false
	}
	return rule.AllowLoopback
}

func validateGatewayIP(ip net.IP, allowLoopback bool) error {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return errors.New("invalid IP address")
	}
	addr = addr.Unmap()
	if addr.IsLoopback() {
		if allowLoopback {
			return nil
		}
		return fmt.Errorf("loopback address %s denied", addr)
	}
	if addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() || gatewayCGNATPrefix.Contains(addr) {
		return fmt.Errorf("non-public address %s denied", addr)
	}
	return nil
}

// Start binds the gateway on 127.0.0.1:0 and begins serving requests.
func (g *EgressGateway) Start() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return errors.New("sandbox gateway: already closed")
	}
	if g.listener != nil {
		return nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("sandbox gateway: listen: %w", err)
	}
	g.listener = ln
	g.baseURL = "http://" + ln.Addr().String()
	g.server = &http.Server{
		Handler:           http.HandlerFunc(g.serveHTTP),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = g.server.Serve(ln)
	}()
	return nil
}

// URL returns the base loopback URL of the running gateway, or empty if stopped.
func (g *EgressGateway) URL() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.baseURL
}

// ProxyURL returns the gateway URL that forwards to the given allowlisted host.
func (g *EgressGateway) ProxyURL(host string) string {
	base := g.URL()
	if base == "" {
		return ""
	}
	return base + "/proxy/" + strings.ToLower(strings.TrimSpace(host))
}

// Env builds environment overrides pointing services at the gateway and
// replacing secret env vars with a non-sensitive placeholder value.
func (g *EgressGateway) Env(serviceBaseEnv map[string]string, placeholderSecretVars []string) map[string]string {
	out := make(map[string]string, len(serviceBaseEnv)+len(placeholderSecretVars)+1)
	if base := g.URL(); base != "" {
		out["BUCKLEY_GATEWAY_URL"] = base
	}
	for k, host := range serviceBaseEnv {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(host) == "" {
			continue
		}
		out[k] = g.ProxyURL(host)
	}
	for _, secretKey := range placeholderSecretVars {
		if strings.TrimSpace(secretKey) == "" {
			continue
		}
		out[secretKey] = gatewayPlaceholderSecret
	}
	return out
}

// StartUnix binds the gateway on a mode-0600 Unix domain socket for CLONE_NEWNET cells.
func (g *EgressGateway) StartUnix(socketPath string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return errors.New("sandbox gateway: already closed")
	}
	if g.listener != nil {
		return nil
	}
	clean := filepath.Clean(socketPath)
	_ = os.Remove(clean)
	if err := os.MkdirAll(filepath.Dir(clean), 0o700); err != nil {
		return fmt.Errorf("sandbox gateway: mkdir socket dir: %w", err)
	}
	ln, err := net.Listen("unix", clean)
	if err != nil {
		return fmt.Errorf("sandbox gateway: listen unix %q: %w", clean, err)
	}
	if err := os.Chmod(clean, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(clean)
		return fmt.Errorf("sandbox gateway: chmod unix socket: %w", err)
	}
	g.listener = ln
	g.socketPath = clean
	g.baseURL = "http://unix"
	g.server = &http.Server{
		Handler:           http.HandlerFunc(g.serveHTTP),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = g.server.Serve(ln)
	}()
	return nil
}

// SocketPath returns the bound Unix socket path when started with StartUnix.
func (g *EgressGateway) SocketPath() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.socketPath
}

// Close gracefully shuts down the gateway listener and idle connections.
func (g *EgressGateway) Close(ctx context.Context) error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	srv := g.server
	sock := g.socketPath
	g.mu.Unlock()
	if g.client != nil {
		g.client.CloseIdleConnections()
	}
	var err error
	if srv != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		err = srv.Shutdown(ctx)
	}
	if sock != "" {
		_ = os.Remove(sock)
	}
	return err
}

func (g *EgressGateway) matchRule(host, reqPath string) (GatewayRule, bool) {
	key := strings.ToLower(strings.TrimSpace(host))
	g.mu.RLock()
	rule, ok := g.rules[key]
	g.mu.RUnlock()
	if !ok {
		return GatewayRule{}, false
	}
	if len(rule.PathPrefixes) == 0 {
		return rule, true
	}
	for _, prefix := range rule.PathPrefixes {
		if strings.HasSuffix(prefix, "/") {
			if strings.HasPrefix(reqPath, prefix) {
				return rule, true
			}
		} else if reqPath == prefix || strings.HasPrefix(reqPath, prefix+"/") {
			return rule, true
		}
	}
	return GatewayRule{}, false
}

func (g *EgressGateway) serveHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/proxy/")
	if !ok || rest == "" {
		http.Error(w, "forbidden: missing gateway target host", http.StatusForbidden)
		return
	}
	host, upstreamPath, hasSlash := strings.Cut(rest, "/")
	if hasSlash {
		upstreamPath = "/" + upstreamPath
	} else {
		upstreamPath = "/"
	}
	rule, allowed := g.matchRule(host, upstreamPath)
	if !allowed {
		http.Error(w, "forbidden: upstream host or path not allowlisted", http.StatusForbidden)
		return
	}

	targetURL := &url.URL{
		Scheme:   rule.Scheme,
		Host:     rule.Host,
		Path:     upstreamPath,
		RawQuery: r.URL.RawQuery,
	}
	var body io.Reader
	if r.Body != nil {
		limited := http.MaxBytesReader(w, r.Body, g.maxBodyBytes)
		buf, rerr := io.ReadAll(limited)
		if rerr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(rerr, &maxErr) {
				http.Error(w, "request entity too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "bad request body", http.StatusBadRequest)
			return
		}
		if len(buf) > 0 {
			body = strings.NewReader(string(buf))
		}
	}
	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL.String(), body)
	if err != nil {
		http.Error(w, "bad gateway request", http.StatusBadRequest)
		return
	}
	nominated := gatewayNominatedHeaders(r.Header)
	for k, vals := range r.Header {
		lk := strings.ToLower(k)
		if gatewayHopByHopHeaders[lk] || nominated[lk] {
			continue
		}
		for _, v := range vals {
			outReq.Header.Add(k, v)
		}
	}
	for _, h := range gatewayStripHeaders {
		outReq.Header.Del(h)
	}
	outReq.Host = rule.Host
	for k, v := range rule.InjectHeaders {
		outReq.Header.Set(k, v)
	}

	resp, err := g.client.Do(outReq)
	if err != nil {
		if strings.Contains(err.Error(), "denied") || strings.Contains(err.Error(), "downgrade") {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, "upstream gateway error: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	respNominated := gatewayNominatedHeaders(resp.Header)
	for k, vals := range resp.Header {
		lk := strings.ToLower(k)
		if gatewayHopByHopHeaders[lk] || respNominated[lk] {
			continue
		}
		if strings.EqualFold(k, "Connection") || strings.EqualFold(k, "Transfer-Encoding") || strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, g.maxBodyBytes))
}
