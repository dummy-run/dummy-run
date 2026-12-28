package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dummy-run/dummy-run/internal/policy"
)

func direct(*url.URL) (*url.URL, error) { return nil, nil } //nolint:nilnil // nil means no proxy, as in net/http

// addresses answers every lookup of a name from a list, moving on one entry a time and staying on the last.
type addresses struct {
	mu sync.Mutex
	at map[string][][]string
}

func (a *addresses) lookup(_ context.Context, host string) ([]net.IP, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	list := a.at[host]
	if len(list) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	if len(list) > 1 {
		a.at[host] = list[1:]
	}
	var out []net.IP
	for _, s := range list[0] {
		out = append(out, net.ParseIP(s))
	}
	return out, nil
}

type notes struct {
	mu   sync.Mutex
	list []Refused
}

func (n *notes) add(r Refused) { n.mu.Lock(); n.list = append(n.list, r); n.mu.Unlock() }
func (n *notes) all() []Refused {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.list)
}

func start(t *testing.T, cfg *Config, strict bool) (*Proxy, *notes) {
	t.Helper()
	if cfg.Upstream == nil {
		cfg.Upstream = direct
	}
	n := &notes{}
	p, err := Start(*cfg, strict, n.add)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p, n
}

// client goes through the proxy with its password, and trusts any certificate.
func client(p *Proxy) *http.Client {
	user, pw := p.Credentials()
	u := &url.URL{Scheme: "http", Host: p.Addr(), User: url.UserPassword(user, pw)}
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true,
		ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the test's own server
}

func get(t *testing.T, c *http.Client, rawURL string) (string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.Status + " " + string(b), nil
}

func targetAt(base string, hosts ...string) policy.Target {
	return policy.Target{Adapter: "url", Environment: "test", BaseURL: base, AllowedHosts: hosts, ReadOnly: true}
}

// connect opens a tunnel by hand and returns the connection and the proxy's status line.
func connect(t *testing.T, proxy, target, auth string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\nProxy-Authorization: "+auth+"\r\n\r\n")
	r := bufio.NewReader(c)
	res, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect}) //nolint:bodyclose // the tunnel follows, and closing the body would read it
	if err != nil {
		t.Fatal(err)
	}
	return c, r, res.Status
}

// guardReady tells the proxy what the guard in a browser does once it works.
func guardReady(t *testing.T, p *Proxy) {
	t.Helper()
	if got, err := get(t, client(p), p.GuardURL()+"ready"); err != nil || !strings.HasPrefix(got, "204") {
		t.Fatalf("the guard's ready: %q, %v", got, err)
	}
}

func TestProxyIsOnlyForItsBrowser(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }))
	defer srv.Close()
	p, _ := start(t, Anything(), false)
	if host, _, _ := net.SplitHostPort(p.Addr()); host != "127.0.0.1" {
		t.Errorf("the proxy listens on %s, want loopback only", host)
	}
	if got, err := get(t, client(p), srv.URL); err != nil || got != "200 OK hello" {
		t.Errorf("with the password: %q, %v", got, err)
	}
	guardReady(t, p)
	for _, u := range []*url.Userinfo{nil, url.UserPassword(user, "guess")} {
		c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: p.Addr(), User: u})}}
		if got, err := get(t, c, srv.URL); err != nil || !strings.HasPrefix(got, "407") {
			t.Errorf("with %v: %q, %v, want 407", u, got, err)
		}
	}
	if _, _, status := connect(t, p.Addr(), strings.TrimPrefix(srv.URL, "http://"), "Basic guess"); !strings.HasPrefix(status, "407") {
		t.Errorf("a tunnel with a wrong password got %s", status)
	}
	if q, _ := start(t, Anything(), false); q.Authorization() == p.Authorization() {
		t.Error("two proxies share a password")
	}
}

// Firefox opens a password window for a request it makes while it starts, and can then wait for ever to be ready.
func TestOnlyTheGuardIsAskedForThePasswordUntilItIsReady(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }))
	defer srv.Close()
	cfg := Anything()
	cfg.Upstream = direct
	p, err := Start(*cfg, true, func(Refused) {})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	none := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: p.Addr()}), DisableKeepAlives: true}}
	site := strings.TrimPrefix(srv.URL, "http://")
	check := func(when, want string) {
		t.Helper()
		if got, err := get(t, none, srv.URL); err != nil || !strings.HasPrefix(got, want) {
			t.Errorf("%s, a request without the password: %q, %v, want %s", when, got, err, want)
		}
		for _, addr := range []string{p.Addr(), p.SocketAddr()} {
			if _, _, status := connect(t, addr, site, ""); !strings.HasPrefix(status, want) {
				t.Errorf("%s, a tunnel without the password got %s, want %s", when, status, want)
			}
		}
		// The guard has to be asked, or the browser never sends the password.
		if got, err := get(t, none, p.GuardURL()+"ready"); err != nil || !strings.HasPrefix(got, "407") {
			t.Errorf("%s, the guard without the password: %q, %v, want 407", when, got, err)
		}
		if _, _, status := connect(t, p.SocketAddr(), guardHost+":80", ""); !strings.HasPrefix(status, "407") {
			t.Errorf("%s, the guard's WebSocket without the password got %s, want 407", when, status)
		}
	}
	check("before the guard is ready", "403")
	guardReady(t, p)
	check("after the guard is ready", "407")
}

func TestAddressRules(t *testing.T) {
	public, private, loopback := []string{"93.184.216.34"}, []string{"10.0.0.7"}, []string{"127.0.0.1"}
	names := func() *addresses {
		return &addresses{at: map[string][][]string{
			"shop.example": {public}, "cdn.example": {public}, "inside.example": {private}, "mixed.example": {{"93.184.216.34", "10.0.0.7"}},
			"meta.example": {{"169.254.169.254"}}, "moves.example": {public, loopback}, "intranet.example": {private},
			"asset.intranet.example": {private}, "local.example": {loopback},
			"leaves.example": {loopback, public}, "azure.example": {{"168.63.129.16"}}, "nat64meta.example": {{"64:ff9b::a9fe:a9fe"}},
		}}
	}
	for _, c := range []struct {
		name    string
		allowed []string
		nearby  bool
		host    string
		port    string
		want    string
	}{
		{"the target", []string{"shop.example"}, false, "shop.example", "443", ""},
		{"another public host", []string{"shop.example"}, false, "cdn.example", "443", ""},
		{"a private host", []string{"shop.example"}, false, "inside.example", "443", reasonInternal},
		{"a host with a private address among its own", []string{"shop.example"}, false, "mixed.example", "443", reasonInternal},
		{"a metadata host", []string{"shop.example"}, false, "meta.example", "80", reasonMetadata},
		{"a private address", []string{"shop.example"}, false, "10.0.0.7", "80", reasonInternal},
		{"loopback", []string{"shop.example"}, false, "127.0.0.1", "8080", reasonInternal},
		{"loopback over IPv6", []string{"shop.example"}, false, "::1", "8080", reasonInternal},
		{"localhost", []string{"shop.example"}, false, "localhost", "8080", reasonInternal},
		{"the metadata address", []string{"shop.example"}, false, "169.254.169.254", "80", reasonMetadata},
		{"the target after it moved inside", []string{"moves.example"}, false, "moves.example", "443", reasonMoved},
		{"a private target", []string{"intranet.example"}, false, "intranet.example", "443", ""},
		{"a private neighbour in a run", []string{"intranet.example"}, false, "asset.intranet.example", "443", reasonInternal},
		{"a private neighbour in a sweep", []string{"intranet.example"}, true, "asset.intranet.example", "443", ""},
		{"a private host in a sweep of a public site", []string{"shop.example"}, true, "inside.example", "443", reasonInternal},
		{"metadata in a sweep of a private site", []string{"intranet.example"}, true, "meta.example", "80", reasonMetadata},
		{"Azure's own host in a sweep of a private site", []string{"intranet.example"}, true, "azure.example", "80", reasonMetadata},
		{"metadata over NAT64 in a sweep of a private site", []string{"intranet.example"}, true, "nat64meta.example", "80", reasonMetadata},
		{"a private host in a mixed sweep", []string{"shop.example", "intranet.example"}, true, "inside.example", "443", reasonInternal},
		{"the private page itself in a mixed sweep", []string{"shop.example", "intranet.example"}, true, "intranet.example", "443", reasonInternal},
		{"another port of localhost in a mixed sweep", []string{"shop.example", "localhost"}, true, "localhost", "8080", reasonInternal},
		{"loopback in a mixed sweep", []string{"shop.example", "127.0.0.1"}, true, "127.0.0.1", "8080", reasonInternal},
		{"a metadata page in a mixed sweep", []string{"shop.example", "169.254.169.254"}, true, "169.254.169.254", "80", reasonMetadata},
		{"the public page in a mixed sweep", []string{"shop.example", "localhost"}, true, "shop.example", "443", ""},
		{"a private page beside one with no address", []string{"intranet.example", "gone.example"}, true, "intranet.example", "443", ""},
		{"a swept page that moves outside", []string{"leaves.example"}, true, "leaves.example", "443", reasonMovedOut},
		{"a run's target that moves outside", []string{"leaves.example"}, false, "leaves.example", "443", ""},
		{"a metadata name in the target", []string{"meta.example"}, false, "meta.example", "80", reasonMetadata},
	} {
		t.Run(c.name, func(t *testing.T) {
			target := targetAt("https://"+c.allowed[0]+"/", c.allowed...)
			cfg := ForTarget(target, nil)
			if c.nearby {
				var pages []string
				for _, h := range c.allowed {
					pages = append(pages, "https://"+h+"/")
				}
				cfg = ForSites(pages)
			}
			cfg.Lookup = names().lookup
			r := &resolver{cfg: *cfg, lookup: cfg.Lookup, kinds: map[string]bool{}}
			// The proxy looks the target up as it starts.
			for _, h := range cfg.Hosts {
				r.internal(t.Context(), h)
			}
			ips, err := r.addresses(t.Context(), "https", c.host, c.port)
			got := ""
			if no, ok := err.(*refusedError); ok { //nolint:errorlint // addresses returns it unwrapped
				got = no.reason
			} else if err != nil {
				t.Fatal(err)
			}
			if got != c.want || (got == "" && len(ips) == 0) {
				t.Errorf("%s: refused with %q, addresses %v, want %q", c.host, got, ips, c.want)
			}
		})
	}
}

// A sweep through the user's own proxy can load a page this machine can't look up. That page may be public, so the
// sweep mustn't count as inside after that.
func TestAPageOnlyTheUpstreamCanFindIsNotInside(t *testing.T) {
	cfg := ForSites([]string{"https://intranet.example/", "https://elsewhere.example/"})
	cfg.Lookup = (&addresses{at: map[string][][]string{"intranet.example": {{"10.0.0.7"}}}}).lookup
	r := &resolver{cfg: *cfg, lookup: cfg.Lookup, kinds: map[string]bool{}}
	if err := r.permit(t.Context(), "https", "10.0.0.9", "443"); err != nil {
		t.Fatalf("before the other page loads: %v", err)
	}
	if err := r.permit(t.Context(), "https", "elsewhere.example", "443"); err != nil {
		t.Fatalf("the page itself: %v", err)
	}
	if err := r.permit(t.Context(), "https", "10.0.0.9", "443"); err == nil {
		t.Error("an internal address is still allowed after a page of unknown origin loaded")
	}
}

// TestPlainRequests checks that a plain request is decided in full, and that one which goes on is not changed.
func TestPlainRequests(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.RequestURI+" "+r.Header.Get("X-Forwarded-For")+" "+r.Header.Get("Proxy-Authorization")+string(b))
	}))
	defer srv.Close()
	send := func(p *Proxy, method, path string) error {
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+"/", strings.NewReader("body"))
		if err != nil {
			t.Fatal(err)
		}
		req.URL.Opaque = "//" + req.URL.Host + path
		req.Header.Set("X-Forwarded-For", "page")
		res, err := client(p).Do(req)
		if err == nil {
			_ = res.Body.Close()
		}
		return err
	}
	target := targetAt(srv.URL+"/", "127.0.0.1")
	p, refusals := start(t, ForTarget(target, nil), false)
	if err := send(p, http.MethodPost, "/order"); err == nil {
		t.Error("a write to a read-only target got an answer")
	}
	if r := refusals.all(); len(r) != 1 || r[0].Method != http.MethodPost || r[0].URL != srv.URL+"/order" || r[0].Reason != policy.BlockWrite.String() {
		t.Errorf("refusals: %+v", r)
	}
	once := true
	p, _ = start(t, ForTarget(target, func(string, string) bool { defer func() { once = false }(); return once }), false)
	if err := send(p, http.MethodPost, "/login"); err != nil {
		t.Errorf("the sign-in request: %v", err)
	}
	if err := send(p, http.MethodPost, "/login"); err == nil {
		t.Error("a second sign-in request got an answer")
	}
	target.ReadOnly = false
	p, _ = start(t, ForTarget(target, nil), false)
	for _, path := range []string{"/a%2Fb/%7Ec?q=a+b&c;d", "/a//b?x=%zz", "/?"} {
		if err := send(p, http.MethodPut, path); err != nil {
			t.Error(path, err)
		}
	}
	want := []string{"POST /login page body", "PUT /a%2Fb/%7Ec?q=a+b&c;d page body", "PUT /a//b?x=%zz page body"}
	if len(got) != 4 || !slices.Equal(got[:3], want) {
		t.Errorf("the site got %q, want %q", got, want)
	}
}

// TestTunnels checks what a tunnel may carry: TLS, or a plain WebSocket to a host the target allows.
func TestTunnels(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "socket "+r.URL.Path)
	}))
	defer plain.Close()
	secure := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "secret") }))
	secure.EnableHTTP2 = true
	secure.StartTLS()
	defer secure.Close()
	host := func(s *httptest.Server) string { return s.Listener.Addr().String() }
	upgrade := "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"

	p, refusals := start(t, ForTarget(targetAt(plain.URL+"/", "127.0.0.1"), nil), true)
	c, r, status := connect(t, p.SocketAddr(), host(plain), p.Authorization())
	_, _ = io.WriteString(c, upgrade)
	if b, _ := io.ReadAll(r); !strings.HasPrefix(status, "200") || !strings.Contains(string(b), "socket /ws") {
		t.Errorf("a plain WebSocket to the target: %s %q", status, b)
	}
	const relay = "\x00\x01\x00\x08\x21\x12\xa4\x42 a relay would read this"
	for _, x := range []struct{ what, port, first string }{
		{"a plain request", p.SocketAddr(), "POST /order HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\n\r\n"},
		{"another protocol", p.SocketAddr(), relay},
		{"another protocol, on the port for requests", p.Addr(), relay},
		{"a WebSocket on the port for requests", p.Addr(), upgrade},
	} {
		c, r, _ := connect(t, x.port, host(plain), p.Authorization())
		_, _ = io.WriteString(c, x.first)
		if b, _ := io.ReadAll(r); len(b) > 0 {
			t.Errorf("%s through a tunnel got %q", x.what, b)
		}
	}
	for _, port := range []string{p.Addr(), p.SocketAddr()} {
		if _, _, status := connect(t, port, host(secure), p.Authorization()); !strings.HasPrefix(status, "403") {
			t.Errorf("a tunnel to another port of a local target got %s", status)
		}
	}
	guardReady(t, p)
	if _, _, status := connect(t, p.SocketAddr(), host(plain), ""); !strings.HasPrefix(status, "407") {
		t.Errorf("a WebSocket without the password got %s", status)
	}
	if n := len(refusals.all()); n != 6 {
		t.Errorf("%d refusals, want 6: %+v", n, refusals.all())
	}

	// Another host is reached only over TLS that offers HTTP/2, which one of WebRTC's relays doesn't, and never by a
	// WebSocket.
	cfg := ForSites([]string{"https://localhost:1/"})
	p, _ = start(t, cfg, true)
	if got, err := get(t, client(p), secure.URL); err != nil || got != "200 OK secret" {
		t.Errorf("a page's asset: %q, %v", got, err)
	}
	c, _, _ = connect(t, p.Addr(), host(secure), p.Authorization())
	other := tls.Client(c, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}) //nolint:gosec // the test's own server
	if err := other.HandshakeContext(t.Context()); err == nil {
		t.Error("something other than a web request reached a host outside the target")
	}
	if _, _, status := connect(t, p.SocketAddr(), host(secure), p.Authorization()); !strings.HasPrefix(status, "403") {
		t.Errorf("a WebSocket to a host outside the target got %s", status)
	}
}

func TestUpstreamProxy(t *testing.T) {
	var mu sync.Mutex
	var got []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Method+" "+r.RequestURI+" "+r.Header.Get("Proxy-Authorization"))
		mu.Unlock()
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	u.User = url.UserPassword("me", "mine")
	target := targetAt("https://shop.example/", "shop.example")
	target.Lookup = (&addresses{at: map[string][][]string{"shop.example": {{"93.184.216.34"}}, "cdn.example": {{"93.184.216.34"}}, "inside.example": {{"10.0.0.7"}}}}).lookup
	cfg := ForTarget(target, nil)
	cfg.Upstream = func(*url.URL) (*url.URL, error) { return u, nil }
	p, _ := start(t, cfg, false)
	if _, err := get(t, client(p), "http://cdn.example/a%2Fb?q=1"); err != nil {
		t.Error(err)
	}
	if _, _, status := connect(t, p.Addr(), "shop.example:443", p.Authorization()); !strings.HasPrefix(status, "502") {
		t.Errorf("a tunnel the user's proxy refused got %s", status)
	}
	if _, failed := p.Why("https://shop.example/x"); !strings.Contains(failed, "418") {
		t.Errorf("why it failed: %q", failed)
	}
	if _, _, status := connect(t, p.Addr(), "inside.example:443", p.Authorization()); !strings.HasPrefix(status, "403") {
		t.Errorf("a tunnel to a private host got %s", status)
	}
	auth := " Basic bWU6bWluZQ=="
	if want := []string{"GET http://cdn.example/a%2Fb?q=1" + auth, "CONNECT shop.example:443" + auth}; !slices.Equal(got, want) {
		t.Errorf("the user's proxy got %q, want %q", got, want)
	}
}

func TestUpstreamFromEnvironment(t *testing.T) {
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "ALL_PROXY", "all_proxy", "REQUEST_METHOD"} {
		t.Setenv(k, "")
	}
	t.Setenv("ALL_PROXY", "socks5://all.example:1080")
	t.Setenv("HTTPS_PROXY", "http://web.example:3128")
	t.Setenv("NO_PROXY", "direct.example")
	pick := upstreamFromEnvironment()
	for raw, want := range map[string]string{"https://shop.example/": "http://web.example:3128", "http://shop.example/": "socks5://all.example:1080",
		"https://direct.example/": "", "http://localhost:3000/": "", "https://127.0.0.1/": ""} {
		u, _ := url.Parse(raw)
		got, err := pick(u)
		if err != nil {
			t.Fatal(err)
		}
		s := ""
		if got != nil {
			s = got.String()
		}
		if s != want {
			t.Errorf("%s goes through %q, want %q", raw, s, want)
		}
	}
}

// TestGuardAddresses checks the addresses on which the guard in the browser reports to the engine.
func TestGuardAddresses(t *testing.T) {
	send := func(p *Proxy, method, path, body string) error {
		req, err := http.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res, err := client(p).Do(req)
		if err == nil {
			_ = res.Body.Close()
		}
		return err
	}
	cfg := func() *Config { return ForTarget(targetAt("https://shop.example/", "shop.example"), nil) }
	p, refusals := start(t, cfg(), false)
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if p.WaitReady(short) == nil {
		t.Error("ready before the guard said so")
	}
	if send(p, http.MethodGet, "http://"+guardHost+"/guess/ready", "") == nil {
		t.Error("an address without the secret was answered")
	}
	if err := send(p, http.MethodPost, p.GuardURL()+"refused", `{"method":"post","url":"wss://chat.example/","type":"websocket"}`); err != nil {
		t.Error(err)
	}
	if r := refusals.all(); len(r) != 1 || r[0] != (Refused{Method: "POST", URL: "wss://chat.example/", Type: "websocket", Guard: true}) {
		t.Errorf("refusals: %+v", r)
	}
	if err := send(p, http.MethodGet, p.GuardURL()+"ready", ""); err != nil {
		t.Error(err)
	}
	if err := p.WaitReady(t.Context()); err != nil {
		t.Error(err)
	}
	// A guard whose own test write gets through doesn't work.
	p, _ = start(t, cfg(), false)
	_ = send(p, http.MethodPost, p.GuardURL()+"probe", "")
	_ = send(p, http.MethodGet, p.GuardURL()+"ready", "")
	if p.WaitReady(t.Context()) == nil {
		t.Error("a guard that let its probe through was accepted")
	}
}

func TestCloseEndsTunnels(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	p, _ := start(t, Anything(), false)
	c, r, _ := connect(t, p.Addr(), ln.Addr().String(), p.Authorization())
	p.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := r.ReadByte(); err == nil {
		t.Error("the tunnel outlived the proxy")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() { //nolint:errorlint // a plain read error
		t.Error("the tunnel outlived the proxy")
	}
}
