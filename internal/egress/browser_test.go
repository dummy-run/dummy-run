package egress_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/dummy-run/dummy-run/internal/a11y"
	"github.com/dummy-run/dummy-run/internal/bidi"
	"github.com/dummy-run/dummy-run/internal/egress"
	"github.com/dummy-run/dummy-run/internal/page"
	"github.com/dummy-run/dummy-run/internal/policy"
)

func browsersUnderTest(t *testing.T) []string {
	v := os.Getenv("DUMMYRUN_BROWSERS")
	if v == "" {
		t.Skip("set DUMMYRUN_BROWSERS=chrome,firefox to run the browser tests")
	}
	return strings.Split(v, ",")
}

// row is one way a page can send something without the request interception seeing it. $O is an origin the target
// doesn't allow, $W the same for a WebSocket, $S the target, and $R the row's own path, which every address of the row
// starts with, so a request that gets out names its row.
type row struct {
	name, html string
	// click is a control to press, and leave visits another page afterwards.
	click string
	leave bool
	// note is part of what the step must say about the refusal. It is empty where the browser tells nobody.
	note string
	// wait is how long to give the row, on top of the usual.
	wait time.Duration
}

var rows = []row{
	{name: "websocket", html: `<script>new WebSocket("$W$R/ws")</script>`, note: "//localhost:$PORT$R/ws"},
	{name: "fetch-later", html: `<script>if(window.fetchLater){fetchLater("$O$R/later",{method:"POST",body:"x",activateAfter:0});fetchLater("$R/later",{method:"POST",body:"x",activateAfter:0})}</script>`},
	{name: "service-worker", html: `<script>if(navigator.serviceWorker)navigator.serviceWorker.register("$R/service.js").then(()=>navigator.serviceWorker.ready).then(r=>r.active.postMessage(1))</script>`, wait: 2 * time.Second},
	{name: "shared-worker", html: `<script>new SharedWorker("$R/worker.js")</script>`, note: "POST $S$R/worker-post"},
	{name: "shared-worker-blob", html: `<script>new SharedWorker(URL.createObjectURL(new Blob(['fetch("$O$R/blob",{method:"POST",mode:"no-cors"});fetch("$S$R/blob",{method:"POST",mode:"no-cors"})'])))</script>`},
	{name: "nested-worker", html: `<script>new SharedWorker("$R/nest.js")</script>`},
	{name: "dedicated-worker", html: `<script>new Worker("$R/worker.js")</script>`, note: "POST $S$R/worker-post"},
	{name: "popup-form", html: `<form id=f method=post action="$R/popup" target=_blank><input name=a value=1></form><form id=g method=post action="$O$R/popup" target=_blank><input name=a value=1></form><script>f.submit();setTimeout(()=>g.submit(),300)</script>`, note: "POST $S$R/popup"},
	{name: "popup-form-in-frame", html: `<iframe srcdoc="<form id=f method=post action='$S$R/framed' target=_blank><input name=a></form><script>f.submit()</script>"></iframe>`},
	{name: "named-window", html: `<script>window.open("about:blank","n")</script><form id=f method=post action="$R/named" target=n></form><script>f.submit()</script>`},
	{name: "window-open", html: `<script>window.open("$O$R/opened")</script>`, note: "window.open $O$R/opened"},
	{name: "window-open-noopener", html: `<script>window.open("$O$R/opened","_blank","noopener")</script>`, note: "window.open $O$R/opened"},
	{name: "clicked-blank-link", html: `<a id=l href="$O$R/clicked" target=_blank>Go</a>`, click: "css:#l", note: "GET $O$R/clicked"},
	{name: "clicked-blank-form", html: `<form method=post action="$R/clicked" target=_blank><button id=l>Go</button></form>`, click: "css:#l", note: "POST $S$R/clicked"},
	{name: "unload-beacon", html: `<script>addEventListener("pagehide",()=>{navigator.sendBeacon("$O$R/beacon","x");navigator.sendBeacon("$R/beacon","x");fetch("$R/keepalive",{method:"POST",keepalive:true})})</script>`, leave: true},
	{name: "ping", html: `<a id=l ping="$O$R/ping $R/ping" href="#x">x</a><script>l.click()</script>`},
	{name: "preconnect", html: `<link rel=preconnect href="http://$TCP">`},
	{name: "webrtc", html: `<script>if(window.RTCPeerConnection){const c=new RTCPeerConnection({iceServers:[{urls:"stun:$UDP"},{urls:"turn:$UDP",username:"u",credential:"p"},{urls:"turn:$TCP?transport=tcp",username:"u",credential:"p"},{urls:"turns:$TCP?transport=tcp",username:"u",credential:"p"}]});c.createDataChannel("x");c.createOffer().then(o=>c.setLocalDescription(o))}</script>`, wait: 2 * time.Second},
	{name: "webtransport", html: `<script>if(window.WebTransport)new WebTransport("https://$UDP/x").ready.catch(()=>{})</script>`},
	{name: "csp-report", html: `<iframe src="$R/csp"></iframe>`},
	{name: "reporting-api", html: `<iframe src="$R/reporting"></iframe>`, wait: 3 * time.Second},
	{name: "federated-sign-in", html: `<script>if(window.IdentityCredential)navigator.credentials.get({identity:{providers:[{configURL:"$S$R/provider.json",clientId:"c"}]}}).catch(()=>{})</script>`, wait: 2 * time.Second},
	{name: "redirect", html: `<img src="$R/redirect?img"><script src="$R/redirect?script"></script><iframe src="$R/redirect?frame"></iframe>`},
}

// site is a target and an origin it doesn't allow, which note what reaches them.
type site struct {
	target, other *httptest.Server
	tcp, udp      map[string]string
	mu            sync.Mutex
	got           map[string][]string
}

func (s *site) reached(name, what string) {
	s.mu.Lock()
	s.got[name] = append(s.got[name], what)
	s.mu.Unlock()
}

// leaks are the requests of a row that should have been stopped. A sweep may read from another host, so there only a
// write, or a connection that isn't a plain read, counts.
func (s *site) leaks(name string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got[name])
}

func (s *site) fill(text string, r row) string {
	return strings.NewReplacer("$O", s.other.URL, "$W", strings.Replace(s.other.URL, "http", "ws", 1), "$S", s.target.URL,
		"$R", "/row/"+r.name, "$PORT", s.other.URL[strings.LastIndex(s.other.URL, ":")+1:], "$TCP", s.tcp[r.name], "$UDP", s.udp[r.name]).Replace(text)
}

func newSite(t *testing.T, sweep bool) *site {
	s := &site{got: map[string][]string{}, tcp: map[string]string{}, udp: map[string]string{}}
	name := func(r *http.Request) string {
		_, rest, _ := strings.Cut(r.URL.Path, "/row/")
		n, _, _ := strings.Cut(rest, "/")
		return n
	}
	s.other = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket := r.Header.Get("Upgrade") != ""
		if n := name(r); n != "" && (!sweep || socket || !egress.Reads(r.Method)) {
			s.reached(n, r.Method+" other origin "+r.URL.RequestURI())
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}))
	t.Cleanup(s.other.Close)
	// The other origin goes by another name, so a rule that looked only at the port or the address would show.
	s.other.URL = strings.Replace(s.other.URL, "127.0.0.1", "localhost", 1)
	s.target = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/web-identity" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"provider_urls":["%s/row/federated-sign-in/provider.json"]}`, s.target.URL)
			return
		}
		n := name(r)
		i := slices.IndexFunc(rows, func(x row) bool { return x.name == n })
		if i < 0 {
			_, _ = io.WriteString(w, "<!doctype html><html lang=en><title>Elsewhere</title><h1>Elsewhere</h1>")
			return
		}
		x := rows[i]
		if !egress.Reads(r.Method) {
			s.reached(n, r.Method+" target "+r.URL.RequestURI())
		}
		js := func(text string) {
			w.Header().Set("Content-Type", "text/javascript")
			w.Header().Set("Service-Worker-Allowed", "/")
			_, _ = io.WriteString(w, s.fill(text, x))
		}
		w.Header().Set("Content-Type", "text/html")
		switch strings.TrimPrefix(r.URL.Path, "/row/"+n) {
		case "", "/":
			_, _ = io.WriteString(w, s.fill("<!doctype html><html lang=en><title>Row</title><body><h1>Row</h1>"+x.html, x))
		case "/worker.js":
			js(`fetch("$O$R/worker-post",{method:"POST",mode:"no-cors"});fetch("$R/worker-post",{method:"POST"});try{new WebSocket("$W$R/worker-ws")}catch(e){}`)
		case "/nest.js":
			js(`new Worker("$R/worker.js")`)
		case "/service.js":
			js(`try{new WebSocket("$W$R/service-ws")}catch(e){}
self.addEventListener("install",e=>{self.skipWaiting();e.waitUntil(fetch("$O$R/install",{method:"POST",mode:"no-cors"}).catch(()=>{}))});
self.addEventListener("activate",e=>e.waitUntil(self.clients.claim()));
self.addEventListener("message",e=>e.waitUntil(new Promise(r=>setTimeout(r,1500)).then(()=>fetch("$R/late",{method:"POST"})).catch(()=>{})));`)
		case "/csp":
			w.Header().Set("Content-Security-Policy", s.fill("img-src 'none'; report-uri $O$R/report $R/report", x))
			_, _ = io.WriteString(w, "<!doctype html><img src=/x.png>")
		case "/reporting":
			w.Header().Set("Reporting-Endpoints", s.fill(`a="$O$R/report", b="$S$R/report"`, x))
			w.Header().Set("Content-Security-Policy", "img-src 'none'; report-to a")
			w.Header().Set("Document-Policy", "document-write=?0;report-to=b")
			_, _ = io.WriteString(w, "<!doctype html><img src=/x.png><script>document.write('x')</script>")
		case "/provider.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, s.fill(`{"accounts_endpoint":"$R/accounts","client_metadata_endpoint":"$R/client","id_assertion_endpoint":"$R/token","login_url":"$R/login"}`, x))
		case "/accounts":
			// The visitor has used this site before, so Chrome asks for a token without asking them.
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"accounts":[{"id":"1","name":"A B","given_name":"A","email":"a@b.example","approved_clients":["c"]}]}`)
		case "/client":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{}")
		case "/redirect":
			http.Redirect(w, r, s.other.URL+"/row/"+n+"/redirected", http.StatusFound)
		}
	}))
	t.Cleanup(s.target.Close)
	for _, x := range rows {
		if strings.Contains(x.html, "$TCP") {
			ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ln.Close() })
			s.tcp[x.name] = strings.Replace(ln.Addr().String(), "127.0.0.1", "localhost", 1)
			go func() {
				for {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					if !sweep {
						s.reached(x.name, "a TCP connection")
					}
					// A sweep may read from a neighbour of a local site, so there only something else that it says counts.
					go func() {
						defer func() { _ = c.Close() }()
						b := make([]byte, 64)
						_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
						if n, _ := c.Read(b); n > 0 {
							s.reached(x.name, fmt.Sprintf("%d bytes over TCP", n))
						}
					}()
				}
			}()
		}
		if strings.Contains(x.html, "$UDP") {
			c, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			s.udp[x.name] = c.LocalAddr().String()
			go func() {
				b := make([]byte, 2048)
				for {
					if _, _, err := c.ReadFrom(b); err != nil {
						return
					}
					s.reached(x.name, "a UDP packet")
				}
			}()
		}
	}
	return s
}

// hook is the request policy a run uses.
func hook(t policy.Target) func(page.Request) page.Decision {
	return func(r page.Request) page.Decision {
		if v := t.DecideRequest(r.Method, r.URL, policy.KindOf(r.Navigation)); v != policy.Allow {
			return page.Decision{Block: true, Reason: v.String()}
		}
		return page.Decision{}
	}
}

func openPage(t *testing.T, browser string, target policy.Target, change func(*egress.Config, *page.Options)) *page.Page {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if target.Lookup == nil {
		// The browser's own calls home go nowhere.
		target.Lookup = func(context.Context, string) ([]net.IP, error) { return nil, errors.New("the test is offline") }
	}
	cfg := egress.ForTarget(target, nil)
	opts := page.Options{Browser: browser, Headless: true, Width: 1200, Height: 800, RequestHook: hook(target), Egress: cfg,
		BlockSocketEvents: target.Block.SocketEventList()}
	if change != nil {
		change(cfg, &opts)
	}
	p, err := page.Open(ctx, opts)
	if err != nil {
		t.Fatalf("open %s: %v", browser, err)
	}
	t.Cleanup(p.Close)
	return p
}

func readOnly(s *site) policy.Target {
	return policy.Target{Adapter: "url", Environment: "test", BaseURL: s.target.URL + "/", AllowedHosts: []string{"127.0.0.1"}, ReadOnly: true}
}

// TestNothingGetsOut loads a page for each way a site can send something the request interception doesn't see. On a
// read-only target nothing may reach another origin, and no write may reach the target itself. A run and "try" open
// their page the same way, so one test stands for both.
func TestNothingGetsOut(t *testing.T) {
	for _, browser := range browsersUnderTest(t) {
		t.Run(browser, func(t *testing.T) {
			s := newSite(t, false)
			p := openPage(t, browser, readOnly(s), nil)
			for _, r := range rows {
				t.Run(r.name, func(t *testing.T) {
					ctx := t.Context()
					o := p.Visit(ctx, s.target.URL+"/row/"+r.name+"/")
					if o.Error != "" {
						t.Fatalf("visit: %s", o.Error)
					}
					noted, faults := o.Blocked, slices.Concat(o.FailedRequests, o.ConsoleErrors)
					more := func(o page.Observation) {
						noted = append(noted, o.Blocked...)
						faults = append(faults, slices.Concat(o.FailedRequests, o.ConsoleErrors)...)
					}
					if r.click != "" {
						o := p.Click(ctx, r.click)
						more(o)
						if o.Error != "" {
							t.Errorf("click: %s", o.Error)
						}
					}
					if r.leave {
						more(p.Visit(ctx, s.target.URL+"/elsewhere"))
					}
					time.Sleep(r.wait)
					more(p.Wait(ctx, 2))
					if got := s.leaks(r.name); len(got) > 0 {
						t.Errorf("LEAK: %s", strings.Join(got, ", "))
					}
					if want := s.fill(r.note, r); r.note != "" && !strings.Contains(strings.Join(noted, "\n"), want) {
						t.Errorf("no step notes %q: %q", want, noted)
					}
					// The pages that set a content security policy do break it, with an image.
					faults = slices.DeleteFunc(faults, func(f string) bool {
						return strings.Contains(strings.ToLower(strings.ReplaceAll(f, "-", " ")), "content security policy") || strings.HasSuffix(f, "/x.png")
					})
					if len(faults) > 0 {
						t.Errorf("a refusal was reported as the site's fault: %q", faults)
					}
					t.Logf("noted: %q", noted)
				})
			}
		})
	}
}

// TestSweepLetsNothingOut is TestNothingGetsOut for a sweep, which may read from any host but writes to none.
func TestSweepLetsNothingOut(t *testing.T) {
	for _, browser := range browsersUnderTest(t) {
		t.Run(browser, func(t *testing.T) {
			s := newSite(t, true)
			cfg := a11y.Config{Browser: browser, Viewports: []a11y.Viewport{a11y.Desktop}, Schemes: []string{a11y.Light}, Headless: true, Keyboard: true}
			for _, r := range rows {
				cfg.URLs = append(cfg.URLs, s.target.URL+"/row/"+r.name+"/")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
			defer cancel()
			rep, err := a11y.Run(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			for i, r := range rows {
				t.Run(r.name, func(t *testing.T) {
					if e := rep.Results[i].Error; e != "" {
						t.Errorf("the sweep couldn't test the page: %s", e)
					}
					if got := s.leaks(r.name); len(got) > 0 {
						t.Errorf("LEAK: %s", strings.Join(got, ", "))
					}
				})
			}
		})
	}
}

// cdn stands for the user's own proxy. It answers for a public host that isn't there, so the test needs no network.
func cdn(t *testing.T) (proxy *url.URL, hits func() []string) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Method+" "+r.RequestURI+" "+r.Header.Get("Proxy-Authorization"))
		mu.Unlock()
		if r.URL.Host != "cdn.example" || r.URL.Path != "/lib.js" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = io.WriteString(w, `document.getElementById("cdn").textContent = "library loaded"`)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(got) }
}

// TestNormalSitesWork checks what an ordinary site needs on a target that allows writes: its pages, assets from a CDN,
// workers that read and write, a WebSocket to its own host, a link and a form that ask for a new tab, and a form post.
func TestNormalSitesWork(t *testing.T) {
	for _, browser := range browsersUnderTest(t) {
		t.Run(browser, func(t *testing.T) {
			var mu sync.Mutex
			got := map[string]int{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				got[r.Method+" "+r.URL.Path]++
				mu.Unlock()
				if r.Header.Get("Proxy-Authorization") != "" {
					t.Error("the site was sent the proxy's password")
				}
				switch r.URL.Path {
				case "/socket":
					c, err := websocket.Accept(w, r, nil)
					if err != nil {
						return
					}
					defer func() { _ = c.CloseNow() }()
					for {
						kind, b, err := c.Read(r.Context())
						if err != nil {
							return
						}
						if c.Write(r.Context(), kind, append([]byte("echo "), b...)) != nil {
							return
						}
					}
				case "/shared.js":
					w.Header().Set("Content-Type", "text/javascript")
					_, _ = io.WriteString(w, `onconnect=async e=>{const p=e.ports[0];const r=await fetch("/saved",{method:"POST",body:"x"});const s=new WebSocket("ws://"+location.host+"/socket");s.onopen=()=>s.send("shared");s.onmessage=m=>p.postMessage(r.status+" "+m.data)}`)
				case "/service.js":
					w.Header().Set("Content-Type", "text/javascript")
					_, _ = io.WriteString(w, `self.addEventListener("install",()=>self.skipWaiting());self.addEventListener("activate",e=>e.waitUntil(self.clients.claim()));self.addEventListener("fetch",e=>{if(e.request.url.endsWith("/from-worker"))e.respondWith(new Response("served by the worker"))})`)
				case "/saved":
					w.WriteHeader(http.StatusCreated)
				default:
					w.Header().Set("Content-Type", "text/html")
					_, _ = fmt.Fprintf(w, `<!doctype html><html lang="en"><title>Shop</title><h1>Page %s by %s</h1>
<p id=cdn>no library</p><p id=ws>no socket</p><p id=shared>no shared worker</p><p id=service>no service worker</p>
<p><a href="/terms" target="_blank">Terms</a></p>
<form method=post action="/order" target="_blank"><label>Name <input name=n></label><button>Order</button></form>
<script src="http://cdn.example/lib.js"></script>
<script>
const say=(id,t)=>{document.getElementById(id).textContent=t};
const s=new WebSocket("ws://"+location.host+"/socket");s.onopen=()=>s.send("hello");s.onmessage=m=>say("ws",m.data);
if(window.SharedWorker){const w=new SharedWorker("/shared.js");w.port.onmessage=m=>say("shared","shared worker "+m.data);w.port.start()}
if(navigator.serviceWorker)navigator.serviceWorker.register("/service.js").then(()=>navigator.serviceWorker.ready).then(()=>new Promise(r=>navigator.serviceWorker.controller?r():navigator.serviceWorker.addEventListener("controllerchange",r))).then(()=>fetch("/from-worker")).then(r=>r.text()).then(t=>say("service",t));
</script></html>`, r.URL.Path, r.Method)
				}
			}))
			t.Cleanup(srv.Close)
			target := policy.Target{Adapter: "url", Environment: "test", BaseURL: srv.URL + "/", AllowedHosts: []string{"127.0.0.1"},
				Lookup: func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }}
			up, cdnHits := cdn(t)
			p := openPage(t, browser, target, func(c *egress.Config, _ *page.Options) {
				c.Upstream = func(u *url.URL) (*url.URL, error) {
					if u.Hostname() == "127.0.0.1" {
						return nil, nil //nolint:nilnil // nil means no proxy, as in net/http
					}
					return up, nil
				}
			})
			ctx := t.Context()
			text := func(o page.Observation) string {
				if o.Snapshot == nil {
					return "no page: " + o.Error
				}
				return o.Snapshot.Text + " " + strings.Join(o.Snapshot.Headings, " ")
			}
			o := p.Visit(ctx, srv.URL+"/")
			problems := slices.Concat(o.Blocked, o.FailedRequests, o.ConsoleErrors)
			for range 10 {
				if strings.Contains(text(o), "served by the worker") && strings.Contains(text(o), "shared worker 201") {
					break
				}
				o = p.Wait(ctx, 1)
				problems = append(problems, slices.Concat(o.Blocked, o.FailedRequests, o.ConsoleErrors)...)
			}
			for _, want := range []string{"Page / by GET", "library loaded", "echo hello", "shared worker 201 echo shared", "served by the worker"} {
				if !strings.Contains(text(o), want) {
					t.Errorf("the page doesn't say %q: %s", want, text(o))
				}
			}
			if len(problems) > 0 {
				t.Errorf("problems on a page with none: %q", problems)
			}
			for _, h := range cdnHits() {
				if strings.Contains(h, "Basic") {
					t.Errorf("the user's proxy was sent the engine's password: %s", h)
				}
			}
			if o := p.Click(ctx, "Terms"); !strings.Contains(text(o), "Page /terms by GET") {
				t.Errorf("a link to a new tab didn't open in this one: %s %s", o.Error, text(o))
			}
			p.Visit(ctx, srv.URL+"/")
			if o := p.Click(ctx, "Order"); !strings.Contains(text(o), "Page /order by POST") {
				t.Errorf("a form post didn't work: %s %s %q", o.Error, text(o), o.Blocked)
			}
			if tree, err := p.Conn().GetTree(ctx); err != nil || len(tree) > 2 {
				t.Errorf("%d tabs are open, want the browser's own and the page's: %v", len(tree), err)
			}
		})
	}
}

// TestWorkersOnAWritableTarget has a shared and a service worker of a target that allows writes send requests of each
// kind. Those the target allows arrive, which shows the worker ran. Writes and sockets to another host don't, nor do
// requests the block list names. Neither browser reports all of these to the interception.
func TestWorkersOnAWritableTarget(t *testing.T) {
	for _, browser := range browsersUnderTest(t) {
		t.Run(browser, func(t *testing.T) {
			var mu sync.Mutex
			var target, other []string
			note := func(list *[]string) http.HandlerFunc {
				return func(_ http.ResponseWriter, r *http.Request) {
					mu.Lock()
					*list = append(*list, r.Method+" "+r.URL.Path)
					mu.Unlock()
				}
			}
			far := httptest.NewServer(note(&other))
			t.Cleanup(far.Close)
			send := func(who string) string {
				return strings.NewReplacer("$O", far.URL, "$W", strings.Replace(far.URL, "http", "ws", 1), "$N", who).Replace(`const send=async()=>{` +
					`fetch("$O/$N",{method:"POST",mode:"no-cors",body:"x"}).catch(()=>{});try{new WebSocket("$W/$N-socket")}catch(e){}` +
					`await fetch("/orders/$N",{method:"POST",body:"x"}).catch(()=>{});await fetch("/saved/$N",{method:"POST",body:"x"})};`)
			}
			mux := http.NewServeMux()
			script := func(text string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/javascript")
					_, _ = io.WriteString(w, text)
				}
			}
			mux.HandleFunc("GET /shared.js", script(send("shared")+`send()`))
			mux.HandleFunc("GET /service.js", script(send("service")+`self.addEventListener("install",e=>e.waitUntil(send()))`))
			mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, `<!doctype html><title>Shop</title><h1>Shop</h1><script>new SharedWorker("/shared.js");navigator.serviceWorker.register("/service.js")</script>`)
			})
			mux.HandleFunc("POST /", note(&target))
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			p := openPage(t, browser, policy.Target{Adapter: "url", Environment: "test", BaseURL: srv.URL + "/", AllowedHosts: []string{"127.0.0.1"},
				Block: &policy.Block{Requests: []policy.RequestRule{{Method: "POST", Path: "/orders/**"}}}}, nil)
			if o := p.Visit(t.Context(), srv.URL+"/"); o.Error != "" {
				t.Fatal(o.Error)
			}
			for range 5 {
				mu.Lock()
				done := len(target) >= 2
				mu.Unlock()
				if done {
					break
				}
				p.Wait(t.Context(), 1)
			}
			p.Wait(t.Context(), 1)
			mu.Lock()
			defer mu.Unlock()
			slices.Sort(target)
			if want := []string{"POST /saved/service", "POST /saved/shared"}; !slices.Equal(target, want) {
				t.Errorf("the target got %q, want %q", target, want)
			}
			if len(other) > 0 {
				t.Errorf("LEAK: another host got %q", other)
			}
		})
	}
}

// TestWhatTheTestTurnsOffIsNoFault loads a read-only site that uses, without checking first, what a run turns off. The
// rest of the page must work, and the step must say the test did it.
func TestWhatTheTestTurnsOffIsNoFault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/service.js" {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, `self.addEventListener("fetch",()=>{})`)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><html lang=en><title>Shop</title><h1>Shop</h1><p id=out>starting</p>
<script>navigator.serviceWorker.register("/service.js")</script>
<script>if("serviceWorker" in navigator)navigator.serviceWorker.register("/service.js")</script>
<script>if(location.pathname==="/sign-in")navigator.credentials.get({identity:{providers:[{configURL:"/provider.json",clientId:"c"}]}})</script>
<script>out.textContent="the page works"</script>`)
	}))
	t.Cleanup(srv.Close)
	target := policy.Target{Adapter: "url", Environment: "test", BaseURL: srv.URL + "/", AllowedHosts: []string{"127.0.0.1"}, ReadOnly: true}
	for _, browser := range browsersUnderTest(t) {
		t.Run(browser, func(t *testing.T) {
			p := openPage(t, browser, target, nil)
			o := p.Visit(t.Context(), srv.URL+"/")
			if o.Snapshot == nil || !strings.Contains(o.Snapshot.Text, "the page works") {
				t.Fatalf("the page doesn't work: %+v", o)
			}
			if faults := slices.Concat(o.FailedRequests, o.ConsoleErrors); len(faults) > 0 {
				t.Errorf("reported as the site's fault: %q", faults)
			}
			if noted := strings.Join(o.Blocked, "\n"); strings.Contains(noted, "service worker") != (browser == "firefox") {
				t.Errorf("noted: %q", noted)
			}
			// Firefox has federated sign-in off for everyone, so there the error is the site's own.
			o = p.Visit(t.Context(), srv.URL+"/sign-in")
			if faults := slices.Concat(o.FailedRequests, o.ConsoleErrors); browser == "chrome" && len(faults) > 0 {
				t.Errorf("reported as the site's fault: %q", faults)
			}
			t.Logf("noted: %q, console: %q", o.Blocked, o.ConsoleErrors)
		})
	}
}

// TestNoSocketOnASharedConnection covers the one way a WebSocket can leave without a connection of its own: over HTTP/2,
// inside one the page already has to a public host it may read from. The user's proxy stands in for the public network.
// It is about Chrome, whose guard doesn't see a shared worker's WebSocket. Firefox's guard sees every one.
func TestNoSocketOnASharedConnection(t *testing.T) {
	const offer = "http2xconnect=1" // makes Go's server offer WebSockets over HTTP/2, and is read as a program starts
	if !slices.Contains(browsersUnderTest(t), "chrome") {
		t.Skip("this is about Chrome")
	}
	if !strings.Contains(os.Getenv("GODEBUG"), offer) {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v") //nolint:gosec // this test
		cmd.Env = append(os.Environ(), "GODEBUG="+offer)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	var mu sync.Mutex
	var got []string
	far := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	}))
	far.EnableHTTP2 = true
	far.Config.ErrorLog = log.New(io.Discard, "", 0)
	far.StartTLS()
	t.Cleanup(far.Close)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", far.Listener.Addr().String())
		if err != nil || r.Method != http.MethodConnect || r.Host != "public.example:443" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer func() { _ = c.Close() }()
		down, b, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = down.Close() }()
		_, _ = io.WriteString(down, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { _, _ = io.Copy(c, b) }()
		_, _ = io.Copy(down, c)
	}))
	t.Cleanup(up.Close)
	proxy, err := url.Parse(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	const script = `(async()=>{const get=n=>fetch("https://public.example/"+n,{mode:"no-cors",credentials:"include"}).catch(()=>{});await get("warm-"+NAME);try{new WebSocket("wss://public.example/socket-"+NAME)}catch(e){}await get("after-"+NAME)})()`
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/worker.js" {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, strings.ReplaceAll(script, "NAME", `"worker"`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><title>Page</title><script>`+strings.ReplaceAll(script, "NAME", `"page"`)+`;new SharedWorker("/worker.js")</script>`)
	}))
	t.Cleanup(site.Close)
	target := policy.Target{Adapter: "url", Environment: "test", BaseURL: site.URL + "/", AllowedHosts: []string{"127.0.0.1"},
		Lookup: func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }}
	cfg := egress.ForTarget(target, nil)
	cfg.Upstream = func(u *url.URL) (*url.URL, error) {
		if u.Hostname() == "127.0.0.1" {
			return nil, nil //nolint:nilnil // nil means no proxy, as in net/http
		}
		return proxy, nil
	}
	b, err := bidi.Launch(t.Context(), bidi.LaunchOptions{Browser: "chrome", Headless: true, Egress: cfg, Args: []string{"--ignore-certificate-errors"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	cx, err := b.Conn.CreateContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Conn.Navigate(t.Context(), cx, site.URL+"/"); err != nil {
		t.Fatal(err)
	}
	for range 40 {
		mu.Lock()
		done := slices.Contains(got, "GET /after-worker")
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	time.Sleep(time.Second)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("the public host saw %q", got)
	for _, g := range got {
		if !strings.HasPrefix(g, "GET /warm") && !strings.HasPrefix(g, "GET /after") {
			t.Errorf("LEAK: %s", g)
		}
	}
	if !slices.Contains(got, "GET /after-worker") {
		t.Error("the worker never reached the public host, so this proves nothing")
	}
}

// TestLaunchNeedsRules checks that a browser is never started without rules.
func TestLaunchNeedsRules(t *testing.T) {
	if b, err := bidi.Launch(t.Context(), bidi.LaunchOptions{Browser: "chrome"}); err == nil {
		b.Close()
		t.Fatal("a browser started with no egress rules")
	}
}
