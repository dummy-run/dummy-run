package bidi

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dummy-run/dummy-run/internal/egress"
)

// guardFiles are the extensions that hold the egress rules in each browser.
//
//go:embed guard/chrome guard/firefox
var guardFiles embed.FS

// Refusal is one request that the browser's guard or the engine's proxy refused. Nothing of it left the machine.
type Refusal struct {
	// Context is the tab or frame that sent it. It is empty for a worker, a pop-up or a page that has gone.
	Context string
	// Navigation is true for a page load.
	Navigation bool
	// Method is empty when only the connection is known, as for a proxied https request. URL is then just the host.
	Method, URL string
	// Reason is set when the refusal has a reason of its own, such as a private address. Otherwise the target's rules
	// refused it.
	Reason string
}

// matchWait is how long a refusal waits for the browser's own report of the same request, which says which tab it
// came from. A request from a worker never gets one.
const matchWait = 400 * time.Millisecond

// guard is the browser's side of the egress rules, and the one place that learns of every request they refuse.
type guard struct {
	conn    *Conn
	browser string
	proxy   *egress.Proxy
	// context is the extension's page in Chrome, which the engine talks to. Firefox's guard has none.
	context string

	mu sync.Mutex
	// waiting holds refusals the guard or the proxy reported first, by key, until the browser's report or matchWait.
	waiting map[string][]*time.Timer
	// known counts refusals the browser reported first, so the guard's own report of one isn't counted again.
	known map[string]int
	// handlers are called once for each refusal, by the number OnRefused gave each.
	handlers map[int]func(Refusal)
	next     int
}

func newGuard(browser string) *guard {
	return &guard{browser: browser, waiting: map[string][]*time.Timer{}, known: map[string]int{}, handlers: map[int]func(Refusal){}}
}

// OnRefused calls f once for every request the guard or the proxy refuses, whichever tab or worker it came from. A
// request an interception fails is not among them.
func (c *Conn) OnRefused(f func(Refusal)) (remove func()) {
	g := c.guard
	if g == nil {
		return func() {}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	id := g.next
	g.next++
	g.handlers[id] = f
	return func() {
		g.mu.Lock()
		delete(g.handlers, id)
		g.mu.Unlock()
	}
}

// RefusalsPending reports whether a refusal is still waiting to be matched to its tab.
func (c *Conn) RefusalsPending() bool {
	if c.guard == nil {
		return false
	}
	c.guard.mu.Lock()
	defer c.guard.mu.Unlock()
	return len(c.guard.waiting) > 0
}

// Refused reports whether a failed request is one OnRefused reports, so it isn't also taken for the site's fault.
func (c *Conn) Refused(e FetchError) bool {
	return c.guard != nil && c.guard.refused(e)
}

// WhyFailed says why the engine's proxy couldn't connect for a request, such as "connection refused", or nothing. The
// browser itself knows only that the proxy failed.
func (c *Conn) WhyFailed(rawURL string) string {
	if c.guard == nil {
		return ""
	}
	_, failed := c.guard.proxy.Why(rawURL)
	return failed
}

func (g *guard) refused(e FetchError) bool {
	if e.ErrorText == "net::ERR_BLOCKED_BY_CLIENT" {
		return true
	}
	if !proxyError(e.ErrorText) {
		return false
	}
	why, _ := g.proxy.Why(e.Request.URL)
	return why != ""
}

// proxyError reports whether a browser's error text can come from the proxy turning a request away: a tunnel it
// refused, or a plain request it hung up on.
func proxyError(text string) bool {
	for _, s := range []string{"ERR_TUNNEL_CONNECTION_FAILED", "ERR_EMPTY_RESPONSE", "ERR_CONNECTION_CLOSED", "ERR_CONNECTION_RESET",
		"NS_ERROR_PROXY", "NS_ERROR_NET_RESET", "NS_ERROR_NET_EMPTY_RESPONSE", "NS_ERROR_NET_INTERRUPT", "NS_ERROR_CONNECTION_REFUSED"} {
		if strings.Contains(text, s) {
			return true
		}
	}
	return false
}

func (g *guard) emit(r Refusal) {
	g.mu.Lock()
	hs := slices.Collect(maps.Values(g.handlers))
	g.mu.Unlock()
	for _, h := range hs {
		h(r)
	}
}

// key names a request for matching. A refused connection is known only by its host and port.
func key(method, rawURL string) string {
	if method != "" {
		return method + " " + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "ws": "80"}[u.Scheme]
		if port == "" {
			port = "443"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// fromBrowser takes the browser's report of a request that failed in a tab.
func (g *guard) fromBrowser(e FetchError) {
	if !g.refused(e) {
		return
	}
	r := Refusal{Context: e.Context, Navigation: e.Navigation != "", Method: e.Request.Method, URL: e.Request.URL}
	k := key(r.Method, r.URL)
	if e.ErrorText != "net::ERR_BLOCKED_BY_CLIENT" {
		r.Reason, _ = g.proxy.Why(r.URL)
		if !strings.HasPrefix(r.URL, "http://") {
			k = key("", r.URL)
		}
	}
	g.mu.Lock()
	if ts := g.waiting[k]; len(ts) > 0 {
		if !ts[0].Stop() {
			// Its time ran out just now, so it is being reported without its tab.
			g.mu.Unlock()
			return
		}
		g.dropWaiting(k)
	} else {
		g.known[k]++
		time.AfterFunc(5*time.Second, func() { g.forget(k) })
	}
	g.mu.Unlock()
	g.emit(r)
}

// fromGuard takes a refusal reported by the guard's own script or by the proxy.
func (g *guard) fromGuard(r Refusal) {
	k := key(r.Method, r.URL)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.known[k] > 0 {
		if g.known[k]--; g.known[k] == 0 {
			delete(g.known, k)
		}
		return
	}
	g.waiting[k] = append(g.waiting[k], time.AfterFunc(matchWait, func() {
		g.emit(r)
		g.mu.Lock()
		g.dropWaiting(k)
		g.mu.Unlock()
	}))
}

// dropWaiting forgets the oldest refusal waiting under k. The caller holds mu.
func (g *guard) dropWaiting(k string) {
	if ts := g.waiting[k]; len(ts) > 1 {
		g.waiting[k] = ts[1:]
		return
	}
	delete(g.waiting, k)
}

func (g *guard) forget(k string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.known[k] > 1 {
		g.known[k]--
		return
	}
	delete(g.known, k)
}

// extensionDir is where the guard's extension goes in the browser's profile, so it is removed with the profile.
func extensionDir(profile string) string { return filepath.Join(profile, "dummyrun-guard") }

// writeExtension puts the guard's extension for a browser in the profile. In Firefox the rules are part of it.
func writeExtension(browser, profile string, rules egress.Rules, p *egress.Proxy) error {
	dir := extensionDir(profile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := guardFiles.ReadDir("guard/" + browser)
	if err != nil {
		return err
	}
	files := map[string][]byte{}
	for _, e := range entries {
		if files[e.Name()], err = guardFiles.ReadFile("guard/" + browser + "/" + e.Name()); err != nil {
			return err
		}
	}
	if browser == "chrome" {
		files["defaults.json"], err = json.Marshal(egress.ChromeDefaults())
	} else {
		cfg := guardConfig(p)
		cfg["rules"] = rules
		var b []byte
		b, err = json.Marshal(cfg)
		files["config.js"] = append(append([]byte("const cfg = "), b...), ";\n"...)
	}
	if err != nil {
		return err
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// guardConfig is what the guard needs to know about the proxy.
func guardConfig(p *egress.Proxy) map[string]any {
	name, password := p.Credentials()
	_, sockets, _ := net.SplitHostPort(p.SocketAddr())
	return map[string]any{"port": p.Port(), "username": name, "password": password, "base": p.GuardURL(), "sockets": sockets}
}

// install puts the guard into a browser that has just started, and waits until the guard has shown that it works and
// that the browser's traffic goes through the proxy. A browser is never handed over without both.
func (g *guard) install(ctx context.Context, b *Browser, rules egress.Rules) error {
	c := b.Conn
	g.conn, g.proxy = c, b.proxy
	c.OnFetchError(g.fromBrowser)
	if err := c.Subscribe(ctx, []string{"network.fetchError"}); err != nil {
		return err
	}
	id, err := c.installExtension(ctx, extensionDir(b.tempDirs[0]))
	if err != nil {
		return err
	}
	if g.browser == "chrome" {
		if err := g.startChrome(ctx, id, rules); err != nil {
			return err
		}
	}
	if err := b.proxy.WaitReady(ctx); err != nil {
		return err
	}
	c.guard = g
	return nil
}

// startChrome opens the extension's page in the browser's own first tab and gives it the rules.
func (g *guard) startChrome(ctx context.Context, extension string, rules egress.Rules) error {
	c := g.conn
	mark, err := randomMark()
	if err != nil {
		return err
	}
	channel := "dr-guard-" + mark
	c.OnScriptMessage(func(m ScriptMessage) {
		if m.Channel != channel {
			return
		}
		s, err := m.Data.String()
		if err != nil {
			return
		}
		var r struct{ Method, URL, Type string }
		if json.Unmarshal([]byte(s), &r) == nil {
			g.fromGuard(Refusal{Method: r.Method, URL: r.URL, Navigation: isPage(r.Type)})
		}
	})
	if err := c.Subscribe(ctx, []string{"script.message"}); err != nil {
		return err
	}
	tree, err := c.GetTree(ctx)
	if err != nil {
		return err
	}
	if len(tree) > 0 {
		g.context = tree[0].Context
	} else if g.context, err = c.CreateContext(ctx); err != nil {
		return err
	}
	if _, err := c.Navigate(ctx, g.context, "chrome-extension://"+extension+"/guard.html"); err != nil {
		return err
	}
	cfg := guardConfig(g.proxy)
	cfg["rules"], cfg["probe"] = rules.Chrome(), !rules.Writes.Any
	return g.call(ctx, "(json, tell) => dummyrunGuard.start(json, tell)", cfg,
		map[string]any{"type": "channel", "value": map[string]any{"channel": channel}})
}

// isPage reports whether an extension's name for a kind of request means a page load.
func isPage(kind string) bool { return kind == "main_frame" || kind == "sub_frame" || kind == "object" }

// fromProxy takes a refusal the proxy made, or one Firefox's guard told it about.
func (g *guard) fromProxy(r egress.Refused) {
	g.fromGuard(Refusal{Method: r.Method, URL: r.URL, Reason: r.Reason, Navigation: r.Guard && isPage(r.Type)})
}

// call runs a function in the guard's page with arg as JSON and any further arguments as they are.
func (g *guard) call(ctx context.Context, function string, arg any, more ...any) error {
	b, err := json.Marshal(arg)
	if err != nil {
		return err
	}
	args := append([]any{map[string]any{"type": "string", "value": string(b)}}, more...)
	var out EvaluateResult
	if err := g.conn.Call(ctx, "script.callFunction", map[string]any{"functionDeclaration": function, "arguments": args,
		"target": target(g.context), "awaitPromise": true}, &out); err != nil {
		return err
	}
	if out.Type != "success" {
		return errors.New(exceptionText(out))
	}
	return nil
}

// installExtension installs an unpacked extension for as long as the browser runs, and returns its ID.
func (c *Conn) installExtension(ctx context.Context, dir string) (string, error) {
	var out struct {
		Extension string `json:"extension"`
	}
	err := c.Call(ctx, "webExtension.install", map[string]any{"extensionData": map[string]any{"type": "path", "path": dir}}, &out)
	return out.Extension, err
}

// AllowSignin lets one method and address past the browser's own rules until EndSignin. The page's request hook still
// decides which request that is, and lets only one through. Firefox needs no exception, since its guard leaves a tab's
// requests to the hook.
func (c *Conn) AllowSignin(ctx context.Context, method, rawURL string) error {
	if c.guard == nil || c.guard.browser != "chrome" {
		return nil
	}
	rule, ok := egress.ChromeSignin(method, rawURL)
	if !ok {
		return fmt.Errorf("bidi: the sign-in address %s can't be turned into a rule", rawURL)
	}
	return c.guard.signin(ctx, rule)
}

// EndSignin takes back what AllowSignin let through.
func (c *Conn) EndSignin(ctx context.Context) error {
	if c.guard == nil || c.guard.browser != "chrome" {
		return nil
	}
	return c.guard.signin(ctx, nil)
}

func (g *guard) signin(ctx context.Context, rule any) error {
	return g.call(ctx, "(json, id) => dummyrunGuard.signin(json, id)", rule, map[string]any{"type": "number", "value": egress.ChromeSigninRule})
}

// randomMark is a value no page can guess.
func randomMark() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("bidi: no random value for the guard: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// chromeGuardArgs are the switches that leave Chrome no way out but the proxy.
func chromeGuardArgs(p *egress.Proxy) []string {
	return []string{
		// Chrome sends WebSockets to the "socks" entry when there is one, whatever kind of proxy it names. Its own rules
		// don't see a shared worker's WebSocket, so the proxy decides those by the port they come to.
		"--proxy-server=http=http://" + p.Addr() + ";https=http://" + p.Addr() + ";socks=http://" + p.SocketAddr(),
		// Without this, Chrome connects to localhost by itself.
		"--proxy-bypass-list=<-loopback>",
		// The proxy looks names up. Chrome never needs to, so a page can't send a name to a DNS server either.
		"--host-resolver-rules=MAP * ~NOTFOUND , EXCLUDE 127.0.0.1",
		"--disable-quic",
		// WebRTC may use a connection through the proxy, which refuses it, and nothing else.
		"--webrtc-ip-handling-policy=disable_non_proxied_udp",
		// Chrome sends the requests of these itself, where neither the extension nor WebDriver BiDi sees them: reports,
		// background downloads, federated sign-in, and sessions and email addresses it proves to a site. The last is no
		// such feature. A page that comes back from that cache keeps frames WebDriver BiDi has lost.
		"--disable-features=Reporting,NetworkErrorLogging,BackgroundFetch,FedCm,DeviceBoundSessions,EmailVerificationProtocol,BackForwardCache",
		// Chrome installs an extension only for a driver connected through a pipe.
		"--remote-debugging-pipe", "--enable-unsafe-extension-debugging",
	}
}

// firefoxGuardPrefs leave Firefox no way out but the proxy. They are in the profile before Firefox starts.
func firefoxGuardPrefs(p *egress.Proxy, noServiceWorkers bool) map[string]any {
	prefs := map[string]any{
		"network.proxy.type":                                      1,
		"network.proxy.http":                                      "127.0.0.1",
		"network.proxy.http_port":                                 p.Port(),
		"network.proxy.ssl":                                       "127.0.0.1",
		"network.proxy.ssl_port":                                  p.Port(),
		"network.proxy.socks":                                     "",
		"network.proxy.no_proxies_on":                             "",
		"network.proxy.allow_hijacking_localhost":                 true,
		"network.proxy.testing_localhost_is_secure_when_hijacked": true,
		// Firefox would otherwise connect by itself when the proxy turns a request away.
		"network.proxy.failover_direct":                     false,
		"network.http.max-persistent-connections-per-proxy": 256,
		// The proxy looks names up. Firefox never needs to.
		"network.dns.disabled":        true,
		"network.dns.disablePrefetch": true,
		"network.trr.mode":            5,
		// HTTP/3 and WebTransport use UDP, which a proxy can't carry.
		"network.http.http3.enable":    false,
		"network.webtransport.enabled": false,
		// WebRTC may use a connection through the proxy and nothing else, and has no kind of server left to reach that way.
		"media.peerconnection.ice.proxy_only": true,
		"media.peerconnection.ice.tcp":        false,
		"media.peerconnection.turn.disable":   true,
		// Federated sign-in sends requests from Firefox itself, where nothing here sees them.
		"dom.security.credentialmanagement.identity.enabled": false,
		"network.captive-portal-service.enabled":             false,
		"network.connectivity-service.enabled":               false,
		"network.http.network_error_logging.enabled":         false,
		// Firefox hides requests to some of Mozilla's own hosts from extensions unless these say otherwise.
		"extensions.webextensions.restrictedDomains": "",
		"extensions.quarantinedDomains.enabled":      false,
	}
	if noServiceWorkers {
		// A second layer for a read-only target. A service worker's requests also miss the interception, and with it
		// the preview access headers.
		prefs["dom.serviceWorkers.enabled"] = false
	}
	return prefs
}

// withoutProxies leaves the user's proxy settings out of a browser's environment. The engine's proxy uses them, and
// they can hold a password.
func withoutProxies(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !strings.HasSuffix(strings.ToUpper(name), "_PROXY") {
			out = append(out, kv)
		}
	}
	return out
}
