package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dummy-run/dummy-run/internal/policy"
)

// user is the name the browser gives the proxy. The password is random for each launch.
const user = "dummyrun"

// guardHost is a name that can't exist. The proxy answers for it itself, so the guard in the browser can reach the
// engine: to show that its traffic goes through, and to say what it refused.
const guardHost = "guard.dummyrun.invalid"

// remember is how long the proxy can say why it refused a connection. A failure the browser reports later than that has
// a cause of its own.
const remember = 5 * time.Second

// Refused is a connection or request the proxy refused, or one the browser's guard refused and told the proxy about.
type Refused struct {
	// Method and URL describe what was refused. A connection has no method, and only the host and port in its URL.
	Method, URL string
	Reason      string
	// Guard is true when the guard in the browser refused it. Type is then the kind of request, such as websocket.
	Guard bool
	Type  string
}

// Proxy is the forward proxy that every connection of one browser goes through. It listens on the loopback address
// only and wants the launch's own password, so no other program on the machine can use it.
type Proxy struct {
	cfg      Config
	password string
	report   func(Refused)
	srv      *http.Server
	ln       net.Listener
	// sockets is a second listener, for a browser that sends its WebSockets to a proxy of their own. It is nil when
	// they come to ln like everything else.
	sockets  net.Listener
	forward  *httputil.ReverseProxy
	resolver *resolver
	// secret is the path the guard's addresses start with.
	secret string
	// ready is closed when the guard has shown it works. breached is set when a write it should have refused came
	// through, and socketsSeen when the guard's own WebSocket came to sockets.
	ready       chan struct{}
	readyOnce   sync.Once
	breached    atomic.Bool
	socketsSeen atomic.Bool

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
	// refused and failed hold, by host:port, why the last connection was refused or couldn't be made.
	refused map[string]refusal
	failed  map[string]string
}

type refusal struct {
	reason string
	at     time.Time
}

// Start starts a proxy for one browser. report is called for everything the proxy refuses, and may be nil.
//
// splitSockets gives WebSockets a second port. Inside TLS a WebSocket looks like any other request, and can even share
// a connection with them, so a browser whose own rules don't cover every WebSocket has to keep them apart.
func Start(cfg Config, splitSockets bool, report func(Refused)) (*Proxy, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("egress: %w", err)
	}
	if cfg.Upstream == nil {
		cfg.Upstream = upstreamFromEnvironment()
	}
	if report == nil {
		report = func(Refused) {}
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("egress: listen: %w", err)
	}
	var sockets net.Listener
	if splitSockets {
		if sockets, err = (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0"); err != nil {
			_ = ln.Close()
			return nil, fmt.Errorf("egress: listen: %w", err)
		}
	}
	p := &Proxy{cfg: cfg, password: hex.EncodeToString(secret[:16]), secret: "/" + hex.EncodeToString(secret[16:]) + "/",
		ready: make(chan struct{}), report: report, ln: ln, sockets: sockets, resolver: newResolver(cfg),
		conns: map[net.Conn]struct{}{}, refused: map[string]refusal{}, failed: map[string]string{}}
	p.forward = p.reverseProxy()
	quiet := log.New(io.Discard, "", 0)
	p.srv = &http.Server{Handler: http.HandlerFunc(p.serve), ReadHeaderTimeout: time.Minute, ErrorLog: quiet, MaxHeaderBytes: 1 << 20}
	go func() { _ = p.srv.Serve(ln) }()
	if sockets != nil {
		go func() { _ = p.srv.Serve(sockets) }()
	}
	return p, nil
}

// Addr is the proxy's host:port.
func (p *Proxy) Addr() string { return p.ln.Addr().String() }

// Port is the proxy's port.
func (p *Proxy) Port() int { return p.ln.Addr().(*net.TCPAddr).Port }

// SocketAddr is the host:port for WebSockets. It is Addr when they have no port of their own.
func (p *Proxy) SocketAddr() string {
	if p.sockets == nil {
		return p.Addr()
	}
	return p.sockets.Addr().String()
}

// Credentials are the name and password the browser must give.
func (p *Proxy) Credentials() (name, password string) { return user, p.password }

// Authorization is the value of the Proxy-Authorization header the browser must send.
func (p *Proxy) Authorization() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+p.password))
}

// GuardURL is what the guard's own addresses start with: "ready", "probe" and "refused" go after it. Only the guard
// knows it.
func (p *Proxy) GuardURL() string { return "http://" + guardHost + p.secret }

// WaitReady waits until the guard has asked for its ready address, which shows that the browser's traffic goes through
// the proxy with the right password. It fails if the guard's probe came through too, since the guard should have
// refused that, or if the browser didn't send the guard's WebSocket to the port for them.
func (p *Proxy) WaitReady(ctx context.Context) error {
	select {
	case <-p.ready:
	case <-ctx.Done():
		return fmt.Errorf("egress: the browser's guard did not report through the proxy: %w", ctx.Err())
	}
	if p.breached.Load() {
		return errors.New("egress: the browser's guard let through a request it should have refused")
	}
	if p.sockets != nil && !p.socketsSeen.Load() {
		return errors.New("egress: the browser doesn't send WebSockets to the proxy meant for them")
	}
	return nil
}

// guardCall answers the guard's own addresses.
func (p *Proxy) guardCall(w http.ResponseWriter, r *http.Request) {
	name, ok := strings.CutPrefix(r.URL.Path, p.secret)
	if !ok {
		hangUp(w)
		return
	}
	// The guard's requests come from an extension's address, and the browser wants to hear that this is allowed.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	switch name {
	case "probe":
		p.breached.Store(true)
	case "ready":
		p.readyOnce.Do(func() { close(p.ready) })
	case "refused":
		var got struct{ Method, URL, Type string }
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&got) == nil && got.URL != "" {
			p.report(Refused{Method: strings.ToUpper(got.Method), URL: got.URL, Type: got.Type, Guard: true})
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// Close stops the proxy and ends every connection. A nil proxy has nothing to close.
func (p *Proxy) Close() {
	if p == nil {
		return
	}
	_ = p.srv.Close()
	p.mu.Lock()
	p.closed = true
	for c := range p.conns {
		_ = c.Close()
	}
	p.mu.Unlock()
}

// Why says what the proxy knows about a failed request: why it refused the connection, or why it couldn't make it.
func (p *Proxy) Why(rawURL string) (refused, failed string) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", ""
	}
	key := hostPort(u)
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.refused[key]; time.Since(r.at) < remember {
		refused = r.reason
	}
	return refused, p.failed[key]
}

func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = defaultPort(u.Scheme)
	}
	return net.JoinHostPort(normHost(u.Hostname()), port)
}

// track keeps a connection so Close can end it. It says no when the proxy is already closed.
func (p *Proxy) track(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.conns[c] = struct{}{}
	return true
}

func (p *Proxy) untrack(c net.Conn) {
	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()
	_ = c.Close()
}

// refuse records and reports something the proxy won't do.
func (p *Proxy) refuse(key string, r Refused) {
	p.mu.Lock()
	p.refused[key] = refusal{r.Reason, time.Now()}
	p.mu.Unlock()
	p.report(r)
}

func (p *Proxy) fail(key string, err error) {
	p.mu.Lock()
	p.failed[key] = plainError(err)
	p.mu.Unlock()
}

func (p *Proxy) succeed(key string) {
	p.mu.Lock()
	delete(p.failed, key)
	p.mu.Unlock()
}

// plainError is the part of a connection error a reader needs, such as "connection refused".
func plainError(err error) string {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return "the name " + dns.Name + " did not resolve"
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		err = op.Err
	}
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 {
		s = s[i+2:]
	}
	return s
}

func (p *Proxy) authorised(r *http.Request) bool {
	got := r.Header.Get("Proxy-Authorization")
	return subtle.ConstantTimeCompare([]byte(got), []byte(p.Authorization())) == 1
}

// mayAsk reports whether a request without the password is asked for it, and not just refused. Only the guard knows the
// password, so until it is ready only its own requests are asked. Firefox makes requests of its own while it starts. It
// would open a password window for them, which can stop it from ever finishing.
func (p *Proxy) mayAsk(r *http.Request) bool {
	select {
	case <-p.ready:
		return true
	default:
		return r.URL.Hostname() == guardHost
	}
}

func (p *Proxy) serve(w http.ResponseWriter, r *http.Request) {
	if !p.authorised(r) {
		if !p.mayAsk(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Proxy-Authenticate", `Basic realm="dummyrun"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
		return
	}
	local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	socket := p.sockets != nil && local != nil && local.String() == p.sockets.Addr().String()
	if r.Method == http.MethodConnect {
		p.tunnel(w, r, socket)
		return
	}
	if socket {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.URL.Host == guardHost {
		p.guardCall(w, r)
		return
	}
	if why := p.cfg.Request(r.Method, r.URL.String()); why != "" {
		p.refuse(hostPort(r.URL), Refused{Method: r.Method, URL: r.URL.String(), Reason: why})
		hangUp(w)
		return
	}
	p.forward.ServeHTTP(w, r)
}

// hangUp ends the connection with no answer, so the browser reports a network error. An error page from the proxy
// would look like the site's own.
func hangUp(w http.ResponseWriter) {
	if h, ok := w.(http.Hijacker); ok {
		if c, _, err := h.Hijack(); err == nil {
			_ = c.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

// reverseProxy sends on plain HTTP requests, as the browser wrote them.
func (p *Proxy) reverseProxy() *httputil.ReverseProxy {
	direct := &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 32, IdleConnTimeout: 90 * time.Second,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			return p.resolver.dial(ctx, "http", host, port)
		}}
	via := &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 32, IdleConnTimeout: 90 * time.Second,
		Proxy: func(r *http.Request) (*url.URL, error) { return p.cfg.Upstream(r.URL) }}
	return &httputil.ReverseProxy{
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			key := hostPort(r.URL)
			up, err := p.cfg.Upstream(r.URL)
			if err != nil {
				return nil, err
			}
			t := direct
			if up != nil {
				if err := p.resolver.permit(r.Context(), "http", r.URL.Hostname(), portOf(r.URL)); err != nil {
					return nil, err
				}
				t = via
				if r.URL.Opaque != "" {
					// A proxy is sent the whole address, not just the path.
					r = r.Clone(r.Context())
					r.URL.Opaque = "//" + r.URL.Host + r.URL.Opaque
				}
			}
			res, err := t.RoundTrip(r)
			if err == nil {
				p.succeed(key)
			}
			return res, err
		}),
		Rewrite: func(r *httputil.ProxyRequest) {
			// The path goes on byte for byte, and so do the query and any forwarding header the page set itself.
			r.Out.URL.Opaque = rawPath(r.In.RequestURI)
			r.Out.URL.RawQuery = r.In.URL.RawQuery
			for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if v := r.In.Header.Values(h); len(v) > 0 {
					r.Out.Header[h] = slices.Clone(v)
				}
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			key := hostPort(r.URL)
			var no *refusedError
			if errors.As(err, &no) {
				p.refuse(key, Refused{Method: r.Method, URL: inURL(r), Reason: no.reason})
			} else if !errors.Is(err, context.Canceled) {
				p.fail(key, err)
			}
			hangUp(w)
		},
	}
}

// inURL is the address of a request whose path has been moved to Opaque.
func inURL(r *http.Request) string {
	u := *r.URL
	if u.Opaque != "" {
		u.Path, u.RawPath, u.Opaque = u.Opaque, "", ""
		if d, err := url.PathUnescape(u.Path); err == nil {
			u.RawPath, u.Path = u.Path, d
		}
	}
	return u.String()
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// rawPath is the path of an absolute request address, exactly as the browser sent it.
func rawPath(uri string) string {
	_, rest, _ := strings.Cut(uri, "://")
	i := strings.IndexAny(rest, "/?")
	if i < 0 || rest[i] == '?' {
		return "/"
	}
	rest = rest[i:]
	if q := strings.IndexByte(rest, '?'); q >= 0 {
		rest = rest[:q]
	}
	// A path that starts with two slashes would be read as a host.
	if strings.HasPrefix(rest, "//") {
		return ""
	}
	return rest
}

func portOf(u *url.URL) string {
	if u.Port() != "" {
		return u.Port()
	}
	return defaultPort(u.Scheme)
}

// tunnel answers CONNECT, which the browser uses for https, wss and ws. It connects first, so a site that is down is
// told apart from one that is refused, and then reads what the browser says before anything is passed on.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request, socket bool) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	key := net.JoinHostPort(normHost(host), port)
	u := &url.URL{Scheme: "https", Host: r.Host}
	shown := "https://" + key + "/"
	if socket {
		shown = "wss://" + key + "/"
	}
	refuse := func(reason string) {
		p.refuse(key, Refused{URL: shown, Reason: reason})
	}
	switch {
	case socket && host == guardHost:
		// The guard opens this one to give the browser the password for this port. There is nothing behind it.
		p.socketsSeen.Store(true)
		w.WriteHeader(http.StatusForbidden)
		return
	case socket && !p.mayOpenSocket(r.Host):
		refuse(policy.BlockHost.String())
		w.WriteHeader(http.StatusForbidden)
		return
	case p.sockets != nil && chromePush(host):
		w.WriteHeader(http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	up, err := p.connect(ctx, u, host, port)
	if err != nil {
		var no *refusedError
		if errors.As(err, &no) {
			refuse(no.reason)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		p.fail(key, err)
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	p.succeed(key)
	defer p.untrack(up)
	h, ok := w.(http.Hijacker)
	if !ok || !p.track(up) {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	down, buffered, err := h.Hijack()
	if err != nil {
		return
	}
	defer p.untrack(down)
	if !p.track(down) {
		return
	}
	_ = down.SetDeadline(time.Time{})
	if _, err := io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	first, why, err := p.inspect(buffered.Reader, host, port, socket)
	if err != nil {
		if why != "" {
			refuse(why)
		}
		return
	}
	if _, err := up.Write(first); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(up, buffered.Reader)
		closeWrite(up)
		close(done)
	}()
	_, _ = io.Copy(down, up)
	closeWrite(down)
	<-done
}

// mayOpenSocket reports whether a WebSocket may go to a host and port, with TLS or without. inspect checks again once
// it knows which.
func (p *Proxy) mayOpenSocket(hostport string) bool {
	s := p.cfg.Rules.Sockets
	return s.Has(&url.URL{Scheme: "wss", Host: hostport}) || s.Has(&url.URL{Scheme: "ws", Host: hostport})
}

// chromePush reports whether a host is one Chrome keeps a push connection to. No page asked for it, so it is refused
// without a word on any step.
func chromePush(host string) bool {
	host = normHost(host)
	return host == "mtalk.google.com" || strings.HasSuffix(host, "-mtalk.google.com")
}

func closeWrite(c net.Conn) {
	if t, ok := c.(interface{ CloseWrite() error }); ok {
		_ = t.CloseWrite()
		return
	}
	_ = c.Close()
}

var errNotAllowed = errors.New("egress: not allowed")

// notWeb is why the proxy refuses a tunnel that carries something other than a web request.
const notWeb = "not a web connection"

// inspect reads the start of what the browser sends through a tunnel: a TLS handshake or a plain WebSocket request. It
// returns the bytes it read, to pass on, or an error and why. Anything else is refused, which stops a page using a
// tunnel for another protocol, such as WebRTC's relays.
func (p *Proxy) inspect(r *bufio.Reader, host, port string, socket bool) (first []byte, why string, err error) {
	b, err := r.Peek(1)
	if err != nil {
		return nil, "", err
	}
	var seen bytes.Buffer
	tee := io.TeeReader(r, &seen)
	if b[0] == 0x16 {
		hello := readHello(tee)
		switch {
		case hello == nil:
			return nil, notWeb, errNotAllowed
		case socket && !p.cfg.Rules.Sockets.Has(&url.URL{Scheme: "wss", Host: net.JoinHostPort(host, port)}):
			return nil, policy.BlockHost.String(), errNotAllowed
		case socket, p.sockets == nil, p.cfg.Own("https", host, port), slices.Contains(hello.SupportedProtos, "h2"):
			return seen.Bytes(), "", nil
		}
		// A browser that keeps WebSockets apart offers HTTP/2 for every other request. This is one of WebRTC's relays.
		return nil, notWeb, errNotAllowed
	}
	// Only a plain WebSocket opens a tunnel without TLS, and it starts with GET.
	if b[0] != 'G' || p.sockets != nil && !socket {
		return nil, notWeb, errNotAllowed
	}
	req, err := http.ReadRequest(bufio.NewReader(&oneByte{tee}))
	if err != nil || req.Method != http.MethodGet || !strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
		return nil, notWeb, errNotAllowed
	}
	// nosemgrep: javascript.lang.security.detect-insecure-websocket.detect-insecure-websocket -- the address of a page's own WebSocket, to check
	ws := "ws://" + net.JoinHostPort(host, port) + req.URL.RequestURI()
	if why := p.cfg.Request(http.MethodGet, ws); why != "" {
		return nil, why, errNotAllowed
	}
	return seen.Bytes(), "", nil
}

// oneByte hands out a byte at a time, so the request reader takes nothing past the end of the request.
type oneByte struct{ r io.Reader }

func (o *oneByte) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	return o.r.Read(b[:1])
}

// readHello reads a TLS ClientHello, or returns nil when there isn't one. The standard library parses it, and stops
// before it answers.
func readHello(r io.Reader) *tls.ClientHelloInfo {
	var hello *tls.ClientHelloInfo
	_ = tls.Server(&helloConn{r: r}, &tls.Config{MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			hello = h
			return nil, errNotAllowed
		}}).HandshakeContext(context.Background())
	return hello
}

// helloConn is a connection that can only be read.
type helloConn struct {
	net.Conn
	r io.Reader
}

func (c *helloConn) Read(b []byte) (int, error)       { return c.r.Read(b) }
func (c *helloConn) Write([]byte) (int, error)        { return 0, io.ErrClosedPipe }
func (c *helloConn) SetDeadline(time.Time) error      { return nil }
func (c *helloConn) SetReadDeadline(time.Time) error  { return nil }
func (c *helloConn) SetWriteDeadline(time.Time) error { return nil }
func (c *helloConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (c *helloConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c *helloConn) Close() error                     { return nil }
