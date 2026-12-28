package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
	xproxy "golang.org/x/net/proxy"

	"github.com/dummy-run/dummy-run/internal/policy"
)

// refusedError is a connection the rules don't allow, as opposed to one that failed.
type refusedError struct{ reason string }

func (e *refusedError) Error() string { return "egress: refused: " + e.reason }

const (
	reasonInternal = "a private or local address"
	reasonMetadata = "a cloud metadata address"
	reasonMoved    = "the host now resolves to a private or local address"
)

// metadata are addresses where a cloud machine reads its own identity, outside the link-local range that is refused
// as a whole: AWS over IPv6, Azure's host, Alibaba Cloud and Oracle Cloud.
var metadata = []net.IP{net.ParseIP("fd00:ec2::254"), net.ParseIP("168.63.129.16"), net.ParseIP("100.100.100.200"), net.ParseIP("192.0.0.192")}

func isMetadata(ip net.IP) bool {
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	return slices.ContainsFunc(metadata, ip.Equal)
}

// resolver turns a host into the addresses the browser may connect to.
type resolver struct {
	cfg    Config
	lookup policy.LookupFunc
	mu     sync.Mutex
	// kinds says, for each of the target's own hosts, whether it was internal when it was first looked up.
	kinds map[string]*hostKind
}

type hostKind struct {
	once     sync.Once
	known    bool
	internal bool
}

func newResolver(cfg Config) *resolver {
	r := &resolver{cfg: cfg, lookup: cfg.Lookup, kinds: map[string]*hostKind{}}
	if r.lookup == nil {
		r.lookup = policy.LookupHost
	}
	for _, h := range cfg.Hosts {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r.internal(ctx, h)
		}()
	}
	return r
}

// internal reports whether one of the target's own hosts was internal when the browser started. A lookup that fails
// isn't kept, so the next connection asks again.
func (r *resolver) internal(ctx context.Context, host string) (internal, known bool) {
	host = normHost(host)
	r.mu.Lock()
	k := r.kinds[host]
	if k == nil {
		k = &hostKind{}
		r.kinds[host] = k
	}
	r.mu.Unlock()
	k.once.Do(func() {
		if ip := net.ParseIP(host); ip != nil {
			k.internal, k.known = policy.InternalIP(ip), true
			return
		}
		if policy.InternalName(host) {
			k.internal, k.known = true, true
			return
		}
		ips, err := r.lookup(ctx, host)
		if err != nil || len(ips) == 0 {
			return
		}
		k.known = true
		k.internal = !slices.ContainsFunc(ips, func(ip net.IP) bool { return !policy.InternalIP(ip) })
	})
	if !k.known {
		r.mu.Lock()
		if r.kinds[host] == k {
			delete(r.kinds, host)
		}
		r.mu.Unlock()
	}
	return k.internal, k.known
}

// nearby reports whether the target is internal and may load from other internal hosts.
func (r *resolver) nearby(ctx context.Context) bool {
	if !r.cfg.Nearby {
		return false
	}
	for _, h := range r.cfg.Hosts {
		if internal, _ := r.internal(ctx, h); internal {
			return true
		}
	}
	return false
}

// addresses looks a host up and returns the addresses a connection may use. It refuses the rest.
func (r *resolver) addresses(ctx context.Context, scheme, host, port string) ([]net.IP, error) {
	host = normHost(host)
	own := r.cfg.Own(scheme, host, port)
	if ip := net.ParseIP(host); ip != nil {
		switch {
		case own || !policy.InternalIP(ip) && !isMetadata(ip):
			return []net.IP{ip}, nil
		case isMetadata(ip):
			return nil, &refusedError{reasonMetadata}
		case r.nearby(ctx):
			return []net.IP{ip}, nil
		}
		return nil, &refusedError{reasonInternal}
	}
	mayBeInternal := false
	switch {
	case own:
		internal, known := r.internal(ctx, host)
		mayBeInternal = internal || !known
	case r.nearby(ctx):
		mayBeInternal = true
	case policy.InternalName(host):
		return nil, &refusedError{reasonInternal}
	}
	ips, err := r.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	var out []net.IP
	why := ""
	for _, ip := range ips {
		switch {
		case isMetadata(ip):
			why = reasonMetadata
		case policy.InternalIP(ip) && !mayBeInternal:
			why = reasonInternal
			if own {
				why = reasonMoved
			}
		default:
			out = append(out, ip)
		}
	}
	// A host outside the target must be public at every address it has. One that mixes the two is trying something.
	if len(out) == 0 && why != "" || why != "" && !own {
		return nil, &refusedError{why}
	}
	if len(out) == 0 {
		return nil, &net.DNSError{Err: "no addresses", Name: host, IsNotFound: true}
	}
	return out, nil
}

// permit is the check for a connection another proxy will make. That proxy looks the name up itself, so an own host
// that this machine can't resolve is left to it.
func (r *resolver) permit(ctx context.Context, scheme, host, port string) error {
	_, err := r.addresses(ctx, scheme, host, port)
	if _, refused := err.(*refusedError); refused || err != nil && !r.cfg.Own(scheme, host, port) { //nolint:errorlint // addresses returns it unwrapped
		return err
	}
	return nil
}

// dial connects to a host at an address that was checked. When there are several it starts the next one a moment
// after the last, and keeps the first that answers.
func (r *resolver) dial(ctx context.Context, scheme, host, port string) (net.Conn, error) {
	ips, err := r.addresses(ctx, scheme, host, port)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		c   net.Conn
		err error
	}
	results := make(chan result, len(ips))
	d := net.Dialer{Timeout: 20 * time.Second}
	start := func(ip net.IP) {
		go func() {
			c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
			results <- result{c, err}
		}()
	}
	next, waiting := 0, 0
	var first error
	begin := func() {
		start(ips[next])
		next++
		waiting++
	}
	begin()
	for {
		var stagger <-chan time.Time
		if next < len(ips) {
			stagger = time.After(250 * time.Millisecond)
		}
		select {
		case res := <-results:
			waiting--
			if res.err == nil {
				// The rest are cancelled, and any that still connected is closed.
				go func(n int) {
					for range n {
						if late := <-results; late.c != nil {
							_ = late.c.Close()
						}
					}
				}(waiting)
				return res.c, nil
			}
			if first == nil {
				first = res.err
			}
			if next < len(ips) {
				begin()
			} else if waiting == 0 {
				return nil, first
			}
		case <-stagger:
			begin()
		}
	}
}

// connect opens the far side of a tunnel, directly or through the user's own proxy.
func (p *Proxy) connect(ctx context.Context, u *url.URL, host, port string) (net.Conn, error) {
	up, err := p.cfg.Upstream(u)
	if err != nil {
		return nil, err
	}
	// Whether TLS follows isn't known yet, so a host and port the target allows either way will do. inspect checks again.
	scheme := "https"
	if !p.cfg.Own(scheme, host, port) && p.cfg.Own("ws", host, port) {
		scheme = "ws"
	}
	if up == nil {
		return p.resolver.dial(ctx, scheme, host, port)
	}
	if err := p.resolver.permit(ctx, scheme, host, port); err != nil {
		return nil, err
	}
	target := net.JoinHostPort(strings.Trim(host, "[]"), port)
	switch up.Scheme {
	case "socks5", "socks5h":
		d, err := xproxy.FromURL(up, &net.Dialer{Timeout: 20 * time.Second})
		if err != nil {
			return nil, err
		}
		if cd, ok := d.(xproxy.ContextDialer); ok {
			return cd.DialContext(ctx, "tcp", target)
		}
		return d.Dial("tcp", target)
	case "http", "https":
		return connectThrough(ctx, up, target)
	}
	return nil, fmt.Errorf("egress: the proxy %s has a scheme this doesn't support", up.Redacted())
}

// connectThrough asks an HTTP proxy for a tunnel.
func connectThrough(ctx context.Context, up *url.URL, target string) (net.Conn, error) {
	d := net.Dialer{Timeout: 20 * time.Second}
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(up.Hostname(), portOf(up)))
	if err != nil {
		return nil, fmt.Errorf("egress: your proxy %s: %w", up.Redacted(), err)
	}
	if up.Scheme == "https" {
		c = tls.Client(c, &tls.Config{ServerName: up.Hostname(), MinVersion: tls.VersionTLS12})
	}
	if t, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(t)
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: http.Header{}}
	if up.User != nil {
		pw, _ := up.User.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(up.User.Username()+":"+pw)))
	}
	if err := req.Write(c); err != nil {
		_ = c.Close()
		return nil, err
	}
	// The far side doesn't speak until the browser does, so nothing after the reply is lost in the buffer.
	res, err := http.ReadResponse(bufio.NewReader(&oneByte{c}), req)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_ = c.Close()
		return nil, fmt.Errorf("egress: your proxy answered %s", res.Status)
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

// upstreamFromEnvironment reads HTTP_PROXY, HTTPS_PROXY and NO_PROXY, and ALL_PROXY for whichever of the first two is
// not set. A loopback address never goes through a proxy.
func upstreamFromEnvironment() func(*url.URL) (*url.URL, error) {
	cfg := httpproxy.FromEnvironment()
	all := os.Getenv("ALL_PROXY")
	if all == "" {
		all = os.Getenv("all_proxy")
	}
	if cfg.HTTPProxy == "" {
		cfg.HTTPProxy = all
	}
	if cfg.HTTPSProxy == "" {
		cfg.HTTPSProxy = all
	}
	return cfg.ProxyFunc()
}
