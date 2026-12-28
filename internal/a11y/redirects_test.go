package a11y

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dummy-run/dummy-run/internal/links"
	"github.com/dummy-run/dummy-run/internal/robots"
)

// site stands in for the web: every public name reaches one server, which answers by host and path. Names ending in
// inside.example resolve to a private address. asked lists the host and path of each request.
type site struct {
	mu    sync.Mutex
	asked []string
	agent string
	// inside counts the requests that reached the machine's own network.
	inside atomic.Int32
	// private is the address of a server on this machine.
	private string
}

func newSite(t *testing.T) *site {
	t.Helper()
	s := &site{}
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.inside.Add(1)
		switch r.URL.Path {
		case "/again":
			http.Redirect(w, r, "/fine", http.StatusFound)
		case "/out-and-back":
			http.Redirect(w, r, "http://web.example/in", http.StatusFound)
		}
	}))
	t.Cleanup(local.Close)
	s.private = local.URL
	var tries atomic.Int32
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked, s.agent = append(s.asked, r.Host+r.URL.Path), r.UserAgent()
		s.mu.Unlock()
		to := map[string]string{
			"/fine-elsewhere": "http://other.example/fine", "/gone-elsewhere": "http://other.example/gone", "/wall-elsewhere": "http://other.example/wall",
			"/in": s.private + "/fine", "/in-by-name": "http://db.inside.example/", "/metadata": "http://169.254.169.254/latest/meta-data/",
			"/loop": "/loop", "/no-host": "http://missing.example/", "/app": "myapp:open?x=1", "/robots-here": "/keep-out", "/one": "/two", "/two": "/three", "/three": "/fine",
		}[r.URL.Path]
		switch {
		case r.URL.Path == "/robots.txt":
			_, _ = fmt.Fprint(w, "User-agent: *\nDisallow: /keep-out\n")
		case to != "":
			w.Header().Set("Location", to)
			w.WriteHeader(http.StatusFound)
		case r.URL.Path == "/nowhere":
			w.WriteHeader(http.StatusFound)
		case r.URL.Path == "/gone":
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/wall":
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/drops-once" && tries.Add(1) == 1:
			panic(http.ErrAbortHandler)
		}
	}))
	web.Config.ErrorLog = nil
	t.Cleanup(web.Close)
	savedLookup, savedDial, savedProxy := guardLookup, guardDial, linkProxy
	t.Cleanup(func() { guardLookup, guardDial, linkProxy = savedLookup, savedDial, savedProxy })
	linkProxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	guardLookup = func(_ context.Context, h string) ([]net.IPAddr, error) {
		switch {
		case strings.HasSuffix(h, "inside.example"):
			return []net.IPAddr{{IP: net.ParseIP("10.1.2.3")}}, nil
		case h == "missing.example":
			return nil, &net.DNSError{Err: "no such host", Name: h, IsNotFound: true}
		case h == "slow.example":
			return nil, context.DeadlineExceeded
		}
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	guardDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch {
		case strings.HasPrefix(addr, "93.184.216.34:"):
			addr = strings.TrimPrefix(web.URL, "http://")
		case addr != strings.TrimPrefix(s.private, "http://"):
			s.inside.Add(1)
			return nil, errors.New("dialled " + addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	return s
}

func outcomes(rs []links.Result) map[string]links.Result {
	out := map[string]links.Result{}
	for _, r := range rs {
		u, _ := url.Parse(r.URL)
		out[u.Path] = r
	}
	return out
}

// A link that redirects is judged by where it ends up. A redirect to the machine the sweep runs on, or to the network
// around it, isn't followed, however it gets there.
func TestRedirectsAreFollowedButStayPublic(t *testing.T) {
	s := newSite(t)
	want := map[string]string{
		"/fine-elsewhere": links.OK, "/one": links.OK, "/drops-once": links.OK, "/nowhere": links.OK, "/app": links.OK,
		"/gone-elsewhere": links.Broken, "/loop": links.Broken, "/no-host": links.Broken, "/wall-elsewhere": links.Refused,
		"/in": links.Skipped, "/in-by-name": links.Skipped, "/metadata": links.Skipped,
	}
	var urls []string
	for p := range want {
		urls = append(urls, "http://web.example"+p)
	}
	// A sweep that may reach private addresses still doesn't follow a public site's redirect to one.
	for _, allowPrivate := range []bool{false, true} {
		got := outcomes(followRedirects(context.Background(), Config{Identify: true}, &Report{}, urls, allowPrivate))
		for p, outcome := range want {
			if got[p].Outcome != outcome {
				t.Errorf("private allowed %v, %s: %+v, want %s", allowPrivate, p, got[p], outcome)
			}
		}
		if n := s.inside.Load(); n != 0 {
			t.Errorf("private allowed %v: %d requests went to a private address", allowPrivate, n)
		}
		if got["/gone-elsewhere"].Code != 404 || !strings.Contains(got["/loop"].Text, "10 redirects") {
			t.Errorf("a broken redirect doesn't say why: %+v, %+v", got["/gone-elsewhere"], got["/loop"])
		}
	}
	if !strings.Contains(s.agent, "DummyRun/") || !strings.Contains(s.agent, "dummyrun.dev/scanner") {
		t.Errorf("the user agent is %q", s.agent)
	}
}

// When every swept site is private, a private link may redirect on its own network. Once it has gone out to a public
// site it can't come back.
func TestAPrivateSiteKeepsItsOwnRedirects(t *testing.T) {
	s := newSite(t)
	urls := []string{s.private + "/again", s.private + "/out-and-back"}
	got := outcomes(followRedirects(context.Background(), Config{}, &Report{}, urls, true))
	if got["/again"].Outcome != links.OK || got["/out-and-back"].Outcome != links.Skipped {
		t.Errorf("%+v", got)
	}
	if n := s.inside.Load(); n != 3 {
		t.Errorf("%d requests to the private site, want 3", n)
	}
}

func TestARedirectRespectsRobots(t *testing.T) {
	s := newSite(t)
	base := &http.Client{Transport: guardedTransport(func(context.Context, string) bool { return false })}
	rep := &Report{robots: &robotsCache{byOrigin: map[string]*robots.Result{}}}
	got := outcomes(followRedirects(context.Background(), Config{RespectRobots: true, HTTPClient: base}, rep,
		[]string{"http://93.184.216.34/robots-here", "http://93.184.216.34/one"}, false))
	if got["/robots-here"].Outcome != links.Skipped || got["/one"].Outcome != links.OK {
		t.Errorf("%+v", got)
	}
	for _, a := range s.asked {
		if strings.HasSuffix(a, "/keep-out") {
			t.Error("a page robots.txt disallows was fetched")
		}
	}
}

// Behind a proxy the sweep can't see which address a name leads to, so a redirect counts as an answer.
func TestARedirectBehindAProxyIsAnAnswer(t *testing.T) {
	s := newSite(t)
	linkProxy = func(*http.Request) (*url.URL, error) { return url.Parse("http://proxy.example:3128") }
	got := followRedirects(context.Background(), Config{}, &Report{}, []string{"http://web.example/gone-elsewhere"}, false)
	if len(got) != 1 || got[0].Outcome != links.OK || len(s.asked) != 0 {
		t.Errorf("%+v, asked %v", got, s.asked)
	}
}

func TestARedirectThatRunsOutOfTime(t *testing.T) {
	newSite(t)
	got := followRedirects(context.Background(), Config{}, &Report{}, []string{"http://slow.example/"}, false)
	if got[0].Outcome != links.TimedOut {
		t.Errorf("%+v, want timed out", got[0])
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if got := followRedirects(ctx, Config{}, &Report{}, []string{"http://web.example/fine-elsewhere"}, false); got[0].Outcome != links.TimedOut {
		t.Errorf("%+v, want timed out once the page's time is up", got[0])
	}
}

// lychee says which links redirect, and the sweep finds out where they lead.
func TestLycheeCheckFollowsWhatRedirects(t *testing.T) {
	newSite(t)
	lychee := filepath.Join(t.TempDir(), "lychee")
	report := `{"error_map":{"stdin":[{"url":"http://web.example/one","status":{"text":"302 Found","code":302}},{"url":"http://web.example/in","status":{"code":302}},` +
		`{"url":"http://web.example/gone-elsewhere","status":{"code":301}},{"url":"http://web.example/gone","status":{"text":"404 Not Found","code":404}}]}}`
	if err := os.WriteFile(lychee, []byte("#!/bin/sh\ncat > /dev/null\necho '"+report+"'\nexit 2\n"), 0o700); err != nil { //nolint:gosec // a test program must be executable
		t.Fatal(err)
	}
	t.Setenv("DUMMYRUN_LYCHEE", lychee)
	urls := []string{"http://web.example/one", "http://web.example/in", "http://web.example/gone-elsewhere", "http://web.example/gone", "http://web.example/fine"}
	rs, err := lycheeCheck(context.Background(), Config{}, &Report{}, urls, false)
	if err != nil || len(rs) != len(urls) {
		t.Fatalf("%+v, %v", rs, err)
	}
	got := outcomes(rs)
	for p, want := range map[string]string{"/one": links.OK, "/in": links.Skipped, "/gone-elsewhere": links.Broken, "/gone": links.Broken, "/fine": links.OK} {
		if got[p].Outcome != want {
			t.Errorf("%s: %+v, want %s", p, got[p], want)
		}
	}
	if to := got["/gone-elsewhere"].Text; to != "redirects to http://other.example/gone" {
		t.Errorf("a broken redirect says %q", to)
	}
}
