package a11y

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dummy-run/dummy-run/internal/links"
	"github.com/dummy-run/dummy-run/internal/telemetry"
)

const (
	// maxRedirects is how many redirects a link may take, and redirectTimeout how long it has for all of them.
	maxRedirects    = 10
	redirectTimeout = 20 * time.Second
	// redirectsAtOnce is how many links are followed at a time, as many as lychee checks.
	redirectsAtOnce = 8
)

var (
	errTooManyRedirects = errors.New("stopped after 10 redirects")
	errRobotsDisallow   = errors.New("redirects to a page robots.txt disallows")
)

// linkProxy is the proxy the environment names for a request, if any. Tests replace it.
var linkProxy = http.ProxyFromEnvironment

// followRedirects says where each link that redirects ends up, by the same rules as a link that doesn't. lychee can't
// do it: it checks an address once, before it asks, so a page could send it to the machine the sweep runs on or the
// network around it through a public site. Here every address is checked as the connection is made.
func followRedirects(ctx context.Context, cfg Config, rep *Report, urls []string, allowPrivate bool) []links.Result {
	out := make([]links.Result, len(urls))
	slots := make(chan struct{}, redirectsAtOnce)
	var wg sync.WaitGroup
	for i, u := range urls {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			out[i] = followRedirect(ctx, cfg, rep, u, allowPrivate)
		})
	}
	wg.Wait()
	return out
}

func followRedirect(ctx context.Context, cfg Config, rep *Report, raw string, allowPrivate bool) links.Result {
	res := links.Result{URL: raw}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		res.Outcome, res.Text = links.Broken, firstLine(err.Error())
		return res
	}
	req.Header.Set("User-Agent", telemetry.RequestUserAgent(cfg.Identify))
	// A proxy makes the connection and looks up the name, so there is no address to check here. The redirect then
	// counts as an answer.
	if p, err := linkProxy(req); err == nil && p != nil {
		res.Outcome = links.OK
		return res
	}
	var resp *http.Response
	for range 2 { // lychee tries a link that fails once more, too
		if resp, err = redirectClient(cfg, rep, allowPrivate).Do(req); err == nil {
			_ = resp.Body.Close()
			res.Code, res.Outcome = resp.StatusCode, links.Classify(resp.StatusCode, false)
			if to := resp.Request.URL; to.String() != raw {
				res.Text = "redirects to " + to.Scheme + "://" + to.Host + to.EscapedPath()
			}
			return res
		}
		if errors.Is(err, errPrivate) || errors.Is(err, errRobotsDisallow) {
			res.Outcome = links.Skipped
			return res
		}
		if errors.Is(err, errTooManyRedirects) || ctx.Err() != nil {
			break
		}
	}
	var failed *url.Error
	if errors.As(err, &failed) {
		if failed.Timeout() || ctx.Err() != nil {
			res.Outcome = links.TimedOut
			return res
		}
		err = failed.Err
	}
	res.Outcome, res.Text = links.Broken, firstLine(err.Error())
	return res
}

// redirectClient follows one link. It connects only to public addresses. When the sweep may reach private ones, a
// link that starts on the private network may stay there, and once it has left it can't come back.
func redirectClient(cfg Config, rep *Report, allowPrivate bool) *http.Client {
	var public atomic.Bool
	public.Store(!allowPrivate)
	t := guardedTransport(func(ctx context.Context, addr string) bool {
		if public.Load() {
			return false
		}
		h, _, _ := net.SplitHostPort(addr)
		if _, err := publicAddrs(ctx, h); errors.Is(err, errPrivate) {
			return true
		}
		public.Store(true)
		return false
	})
	t.DisableKeepAlives = true // so that every request makes a connection, which is where the address is checked
	return &http.Client{Transport: t, Timeout: redirectTimeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return http.ErrUseLastResponse // it opens an app or a mail program, so the redirect is the answer
		}
		if len(via) >= maxRedirects {
			return errTooManyRedirects
		}
		if !cfg.RespectRobots {
			return nil
		}
		// The address is checked before anything is fetched from it, robots.txt included.
		if public.Load() {
			_, err := publicAddrs(req.Context(), req.URL.Hostname())
			if errors.Is(err, errPrivate) {
				return err
			}
			if err != nil {
				return nil //nolint:nilerr // the connection fails for the same reason, and says so
			}
		}
		if ok, _ := rep.robotsAllows(req.Context(), cfg, req.URL.String()); !ok {
			return errRobotsDisallow
		}
		return nil
	}}
}
