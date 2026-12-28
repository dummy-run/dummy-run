package a11y

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dummy-run/dummy-run/internal/egress"
)

// maxSitemapBytes bounds one sitemap download.
const maxSitemapBytes = 8 << 20

type sitemapDoc struct {
	XMLName xml.Name
	URLs    []struct {
		Loc string `xml:"loc"`
	} `xml:"url"`
	Sitemaps []struct {
		Loc string `xml:"loc"`
	} `xml:"sitemap"`
}

// ParseSitemap returns the page URLs in a sitemap, and the URLs of any child sitemaps when the
// document is a sitemap index.
func ParseSitemap(data []byte) (pages, children []string, err error) {
	var d sitemapDoc
	if err := xml.Unmarshal(data, &d); err != nil {
		return nil, nil, fmt.Errorf("sitemap: %w", err)
	}
	switch d.XMLName.Local {
	case "urlset", "sitemapindex":
	default:
		return nil, nil, fmt.Errorf("sitemap: unexpected root element %q", d.XMLName.Local)
	}
	for _, u := range d.URLs {
		if loc := strings.TrimSpace(u.Loc); loc != "" {
			pages = append(pages, loc)
		}
	}
	for _, s := range d.Sitemaps {
		if loc := strings.TrimSpace(s.Loc); loc != "" {
			children = append(children, loc)
		}
	}
	return pages, children, nil
}

// Rebase moves each URL onto the origin of base, keeping its path and query. A sitemap lists the
// production address; the sweep tests a local copy of the same pages.
func Rebase(urls []string, base string) ([]string, error) {
	b, err := url.Parse(base)
	if err != nil || b.Scheme == "" || b.Host == "" {
		return nil, fmt.Errorf("rebase: %q is not an absolute URL", base)
	}
	out := make([]string, 0, len(urls))
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("rebase: %q: %w", raw, err)
		}
		u.Scheme, u.Host = b.Scheme, b.Host
		out = append(out, u.String())
	}
	return out, nil
}

// FetchSitemap downloads a sitemap, following a sitemap index one level deep, and returns the
// page URLs in order without duplicates. When allowed is not nil it is called with each sitemap address
// before that address is requested, and an error stops the fetch.
func FetchSitemap(ctx context.Context, client *http.Client, loc string, allowed func(ctx context.Context, loc string) error) ([]string, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	public := !internalURL(ctx, loc)
	check := func(l string) error {
		if l != loc && public && internalURL(ctx, l) {
			return fmt.Errorf("sitemap %s leads to %s, which is on a private network", loc, l)
		}
		if allowed == nil {
			return nil
		}
		return allowed(ctx, l)
	}
	// A redirect is a new request, so it is checked before it is followed.
	c := *client
	prev := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := check(req.URL.String()); err != nil {
			return err
		}
		if prev != nil {
			return prev(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	client = &c
	if err := check(loc); err != nil {
		return nil, err
	}
	pages, children, err := fetchOne(ctx, client, loc)
	if err != nil {
		return nil, err
	}
	for _, c := range children {
		if err := check(c); err != nil {
			return nil, err
		}
		more, grand, err := fetchOne(ctx, client, c)
		if err != nil {
			return nil, err
		}
		if len(grand) > 0 {
			return nil, fmt.Errorf("sitemap %s: nested sitemap indexes are not followed", c)
		}
		pages = append(pages, more...)
	}
	return dedupe(pages), nil
}

// internalURL reports whether a URL's host is known to be on this machine or a private network.
func internalURL(ctx context.Context, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return false
	}
	internal, _ := egress.InternalHost(ctx, nil, u.Hostname())
	return internal
}

// DropInternal leaves out the pages a public sitemap lists on a private network. A site mustn't be able to send the
// sweep there.
func DropInternal(ctx context.Context, sitemap string, pages []string) (kept, dropped []string) {
	if internalURL(ctx, sitemap) {
		return pages, nil
	}
	byHost := map[string]bool{}
	for _, p := range pages {
		host := ""
		if u, err := url.Parse(p); err == nil {
			host = u.Host
		}
		internal, seen := byHost[host]
		if !seen {
			internal = internalURL(ctx, p)
			byHost[host] = internal
		}
		if internal {
			dropped = append(dropped, p)
		} else {
			kept = append(kept, p)
		}
	}
	return kept, dropped
}

// oneSide refuses a sweep of public and private sites together. The browser would keep every page from the private
// addresses, the private site's own pages included.
func oneSide(ctx context.Context, urls []string) error {
	var inside, outside string
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.Hostname() == inside || u.Hostname() == outside {
			continue
		}
		switch internal, known := egress.InternalHost(ctx, nil, u.Hostname()); {
		case internal:
			inside = u.Hostname()
		case known:
			outside = u.Hostname()
		}
		if inside != "" && outside != "" {
			return fmt.Errorf("a11y: %s is on a private network and %s is public; sweep them separately, so no public page can reach the private network", inside, outside)
		}
	}
	return nil
}

func fetchOne(ctx context.Context, client *http.Client, loc string) (pages, children []string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loc, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("sitemap %s: %w", loc, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("sitemap %s: %w", loc, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("sitemap %s: %s", loc, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSitemapBytes))
	if err != nil {
		return nil, nil, fmt.Errorf("sitemap %s: %w", loc, err)
	}
	return ParseSitemap(data)
}

func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
