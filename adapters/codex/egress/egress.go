// Package egress is the runtime host's egress proxy (#220). It tunnels only to
// the destinations the adapter's own settings name and refuses everything
// else, so a runtime adapter on an internal network reaches the outside only
// through it.
package egress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Addr is where the proxy listens.
const Addr = ":3128"

const (
	dialTimeout   = 10 * time.Second
	headerTimeout = 10 * time.Second
	// placeholder is where the adapter puts a resource identifier in the
	// exec-server address. marker stands in for it while the address is
	// parsed, because braces cannot appear in a host.
	placeholder = "{resource}"
	marker      = "dacresourceplaceholder"
)

// resourceName is what the adapter puts in place of the placeholder
// (resourceIdentifier in environment.go), lowercased as hosts are compared.
var resourceName = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// Settings are the adapter settings the allowlist is derived from.
type Settings struct {
	// BaseURL is the model provider, DAC_CODEX_BASE_URL.
	BaseURL string
	// TokenURL is the token issuer, DAC_ADAPTER_TOKEN_URL, when set.
	TokenURL string
	// ExecServerURL is each environment's exec-server,
	// DAC_CODEX_EXEC_SERVER_URL, when set.
	ExecServerURL string
}

// FromEnv reads the settings under the names the adapter reads them.
func FromEnv(getenv func(string) string) Settings {
	return Settings{
		BaseURL:       strings.TrimSpace(getenv("DAC_CODEX_BASE_URL")),
		TokenURL:      strings.TrimSpace(getenv("DAC_ADAPTER_TOKEN_URL")),
		ExecServerURL: strings.TrimSpace(getenv("DAC_CODEX_EXEC_SERVER_URL")),
	}
}

// destination is one allowed host and port. A pattern matches prefix, one
// resource name, then suffix, all inside one host.
type destination struct {
	host, prefix, suffix, port string
	pattern                    bool
}

func (d destination) String() string {
	if d.pattern {
		return d.prefix + placeholder + d.suffix + ":" + d.port
	}
	return net.JoinHostPort(d.host, d.port)
}

func (d destination) matches(host, port string) bool {
	if port != d.port {
		return false
	}
	if !d.pattern {
		return host == d.host
	}
	if len(host) <= len(d.prefix)+len(d.suffix) || !strings.HasPrefix(host, d.prefix) || !strings.HasSuffix(host, d.suffix) {
		return false
	}
	return resourceName.MatchString(host[len(d.prefix) : len(host)-len(d.suffix)])
}

// Allowlist is the destinations the proxy tunnels to.
type Allowlist struct{ destinations []destination }

// NewAllowlist derives the allowlist from the adapter's settings. A setting it
// cannot read exactly is an error, so a mistake stops the proxy instead of
// widening what it allows.
func NewAllowlist(s Settings) (*Allowlist, error) {
	if s.BaseURL == "" {
		return nil, errors.New("DAC_CODEX_BASE_URL is required")
	}
	model, err := exact("DAC_CODEX_BASE_URL", s.BaseURL)
	if err != nil {
		return nil, err
	}
	list := &Allowlist{destinations: []destination{model}}
	if s.TokenURL != "" {
		issuer, err := exact("DAC_ADAPTER_TOKEN_URL", s.TokenURL)
		if err != nil {
			return nil, err
		}
		list.destinations = append(list.destinations, issuer)
	}
	if s.ExecServerURL != "" {
		execServers, err := execServers(s.ExecServerURL)
		if err != nil {
			return nil, err
		}
		list.destinations = append(list.destinations, execServers)
	}
	return list, nil
}

// Entries lists the allowed destinations, for the log.
func (a *Allowlist) Entries() []string {
	entries := make([]string, 0, len(a.destinations))
	for _, d := range a.destinations {
		entries = append(entries, d.String())
	}
	return entries
}

// Allows reports whether a tunnel to authority, a host and port, is allowed.
func (a *Allowlist) Allows(authority string) bool {
	host, port, ok := splitAuthority(authority)
	return ok && a.allows(host, port)
}

func (a *Allowlist) allows(host, port string) bool {
	for _, d := range a.destinations {
		if d.matches(host, port) {
			return true
		}
	}
	return false
}

func exact(name, raw string) (destination, error) {
	if strings.Contains(raw, placeholder) || strings.Contains(raw, marker) {
		return destination{}, fmt.Errorf("%s must name one host", name)
	}
	host, port, err := parse(name, raw, "https")
	return destination{host: host, port: port}, err
}

// execServers allows the exec-server host the adapter fills in for each
// resource. With the placeholder in its host, it matches one resource name
// beside fixed text in the host's first label, under a domain of at least two
// labels, so it never reaches beyond that domain or matches every name in it.
func execServers(raw string) (destination, error) {
	const name = "DAC_CODEX_EXEC_SERVER_URL"
	if strings.Contains(raw, marker) {
		return destination{}, fmt.Errorf("%s holds a reserved name", name)
	}
	host, port, err := parse(name, strings.ReplaceAll(raw, placeholder, marker), "wss")
	if err != nil {
		return destination{}, err
	}
	switch strings.Count(host, marker) {
	case 0:
		return destination{host: host, port: port}, nil
	case 1:
	default:
		return destination{}, fmt.Errorf("%s may hold %s only once in its host", name, placeholder)
	}
	first, domain, _ := strings.Cut(host, ".")
	prefix, rest, inFirst := strings.Cut(first, marker)
	labels := strings.Split(domain, ".")
	if !inFirst || prefix+rest == "" || len(labels) < 2 || slices.Contains(labels, "") {
		return destination{}, fmt.Errorf("%s must hold %s beside fixed text in the first label of a host under a domain of at least two labels, such as 8765-%s.e2b.app", name, placeholder, placeholder)
	}
	return destination{pattern: true, prefix: prefix, suffix: rest + "." + domain, port: port}, nil
}

func parse(name, raw, scheme string) (host, port string, err error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != scheme || u.Opaque != "" || u.User != nil || u.Hostname() == "" {
		return "", "", fmt.Errorf("%s must be a URL of the form %s://host[:port][/path], with no user information", name, scheme)
	}
	port = u.Port()
	if port == "" {
		port = "443"
	}
	if port, err = normalPort(port); err != nil {
		return "", "", fmt.Errorf("%s has an invalid port", name)
	}
	return normalHost(u.Hostname()), port, nil
}

func splitAuthority(authority string) (host, port string, ok bool) {
	host, port, err := net.SplitHostPort(authority)
	if err != nil || host == "" {
		return "", "", false
	}
	if port, err = normalPort(port); err != nil {
		return "", "", false
	}
	return normalHost(host), port, true
}

func normalHost(host string) string { return strings.ToLower(strings.TrimSuffix(host, ".")) }

func normalPort(port string) (string, error) {
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return "", errors.New("invalid port")
	}
	return strconv.FormatUint(n, 10), nil
}

// Proxy tunnels CONNECT requests to allowed destinations and refuses every
// other request.
type Proxy struct {
	Allowlist *Allowlist
	Dial      func(ctx context.Context, network, address string) (net.Conn, error)
	Logger    *slog.Logger
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		p.Logger.Warn("egress refused: not a tunnel", "method", r.Method)
		http.Error(w, "this proxy only opens tunnels", http.StatusMethodNotAllowed)
		return
	}
	// r.URL.Host is the CONNECT authority; it is empty when the request
	// names a path instead.
	host, port, ok := splitAuthority(r.URL.Host)
	if !ok || !p.Allowlist.allows(host, port) {
		p.Logger.Warn("egress refused", "destination", r.URL.Host)
		http.Error(w, "destination not allowed", http.StatusForbidden)
		return
	}
	address := net.JoinHostPort(host, port)
	ctx, cancel := context.WithTimeout(r.Context(), dialTimeout)
	upstream, err := p.Dial(ctx, "tcp", address)
	cancel()
	if err != nil {
		p.Logger.Warn("egress destination unreachable", "destination", address, "error", err)
		http.Error(w, "destination unreachable", http.StatusBadGateway)
		return
	}
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		_ = upstream.Close()
		p.Logger.Error("egress tunnel failed", "destination", address, "error", err)
		return
	}
	p.Logger.Info("egress tunnel opened", "destination", address)
	tunnel(client, buffered, upstream)
}

// tunnel answers the CONNECT and copies both ways until both sides finish.
func tunnel(client net.Conn, buffered *bufio.ReadWriter, upstream net.Conn) {
	defer func() { _ = client.Close() }()
	defer func() { _ = upstream.Close() }()
	if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if err := buffered.Flush(); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		// The reader holds whatever the client sent after its request.
		_, _ = io.Copy(upstream, buffered.Reader)
		closeWrite(upstream)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	<-done
}

func closeWrite(conn net.Conn) {
	if c, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = c.CloseWrite()
	}
}

// Run derives the allowlist from the adapter's settings and serves the proxy
// on Addr until ctx ends. It returns before listening when a setting cannot
// be read exactly.
func Run(ctx context.Context, getenv func(string) string, logger *slog.Logger) error {
	allow, err := NewAllowlist(FromEnv(getenv))
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", Addr)
	if err != nil {
		return err
	}
	return serve(ctx, listener, &Proxy{Allowlist: allow, Dial: (&net.Dialer{}).DialContext, Logger: logger})
}

func serve(ctx context.Context, listener net.Listener, proxy *Proxy) error {
	server := &http.Server{
		Handler:           proxy,
		ReadHeaderTimeout: headerTimeout,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(proxy.Logger.Handler(), slog.LevelWarn),
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	proxy.Logger.Info("egress proxy listening", "address", listener.Addr().String(), "destinations", proxy.Allowlist.Entries())
	err := server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		<-stopped
		return nil
	}
	return err
}
