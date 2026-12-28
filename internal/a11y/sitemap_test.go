package a11y

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestParseSitemap(t *testing.T) {
	pages, children, err := ParseSitemap([]byte(`<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
<url><loc> https://example.com/a/ </loc></url><url><loc>https://example.com/b/</loc><priority>0</priority></url></urlset>`))
	if err != nil || len(children) != 0 || !reflect.DeepEqual(pages, []string{"https://example.com/a/", "https://example.com/b/"}) {
		t.Fatalf("pages %v children %v err %v", pages, children, err)
	}
	_, children, err = ParseSitemap([]byte(`<sitemapindex><sitemap><loc>https://example.com/s1.xml</loc></sitemap></sitemapindex>`))
	if err != nil || len(children) != 1 {
		t.Fatalf("children %v err %v", children, err)
	}
	if _, _, err = ParseSitemap([]byte(`<html></html>`)); err == nil {
		t.Fatal("a page that is not a sitemap must be refused")
	}
	if _, _, err = ParseSitemap([]byte(`not xml`)); err == nil {
		t.Fatal("bad XML must be refused")
	}
}

func TestRebase(t *testing.T) {
	got, err := Rebase([]string{"https://dummyrun.dev/docs/x/?a=1", "https://dummyrun.dev/"}, "http://127.0.0.1:1313")
	if err != nil || !reflect.DeepEqual(got, []string{"http://127.0.0.1:1313/docs/x/?a=1", "http://127.0.0.1:1313/"}) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := Rebase([]string{"https://a/"}, "nope"); err == nil {
		t.Fatal("a base without a host must be refused")
	}
}

func TestFetchSitemapIndex(t *testing.T) {
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/index.xml", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `<sitemapindex><sitemap><loc>%s/one.xml</loc></sitemap><sitemap><loc>%s/two.xml</loc></sitemap></sitemapindex>`, srv.URL, srv.URL)
	})
	mux.HandleFunc("/one.xml", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `<urlset><url><loc>https://x/a</loc></url><url><loc>https://x/b</loc></url></urlset>`)
	})
	mux.HandleFunc("/two.xml", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `<urlset><url><loc>https://x/b</loc></url><url><loc>https://x/c</loc></url></urlset>`)
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()
	got, err := FetchSitemap(context.Background(), nil, srv.URL+"/index.xml", nil)
	if err != nil || !reflect.DeepEqual(got, []string{"https://x/a", "https://x/b", "https://x/c"}) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := FetchSitemap(context.Background(), nil, srv.URL+"/missing.xml", nil); err == nil {
		t.Fatal("a missing sitemap must be an error")
	}
}

func TestFetchSitemapChecksRedirectTargets(t *testing.T) {
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path)
		if r.URL.Path == "/start.xml" {
			http.Redirect(w, r, "/private.xml", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`<urlset><url><loc>https://x.test/</loc></url></urlset>`))
	}))
	defer srv.Close()
	deny := func(_ context.Context, loc string) error {
		if strings.HasSuffix(loc, "/private.xml") {
			return errors.New("not allowed")
		}
		return nil
	}
	if _, err := FetchSitemap(context.Background(), srv.Client(), srv.URL+"/start.xml", deny); err == nil {
		t.Fatal("a redirect to a refused address was followed")
	}
	for _, h := range hits {
		if h == "/private.xml" {
			t.Error("the refused address was requested")
		}
	}
}

type sitemapSite map[string]string

func (m sitemapSite) RoundTrip(r *http.Request) (*http.Response, error) {
	res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(m[r.URL.String()]))}
	if to, ok := strings.CutPrefix(m[r.URL.String()], "to "); ok {
		res.StatusCode = http.StatusFound
		res.Header.Set("Location", to)
	}
	return res, nil
}

// The addresses are literal, so nothing here looks a name up.
func TestAPublicSitemapCantLeadInside(t *testing.T) {
	ctx := t.Context()
	client := &http.Client{Transport: sitemapSite{
		"https://93.184.216.34/index.xml": `<sitemapindex><sitemap><loc>http://127.0.0.1:1/more.xml</loc></sitemap></sitemapindex>`,
		"https://93.184.216.34/moved.xml": "to http://169.254.169.254/latest",
		"http://127.0.0.1:1/index.xml":    `<sitemapindex><sitemap><loc>http://127.0.0.1:1/more.xml</loc></sitemap></sitemapindex>`,
		"http://127.0.0.1:1/more.xml":     `<urlset><url><loc>http://127.0.0.1:1/a</loc></url></urlset>`,
	}}
	for _, from := range []string{"https://93.184.216.34/index.xml", "https://93.184.216.34/moved.xml"} {
		if got, err := FetchSitemap(ctx, client, from, nil); err == nil || !strings.Contains(err.Error(), "private network") {
			t.Errorf("%s: %v, %v, want it refused", from, got, err)
		}
	}
	if got, err := FetchSitemap(ctx, client, "http://127.0.0.1:1/index.xml", nil); err != nil || len(got) != 1 {
		t.Errorf("a local sitemap: %v, %v", got, err)
	}

	pages := []string{"https://93.184.216.34/", "http://localhost:3000/", "http://10.0.0.7/a", "http://10.0.0.7/b", "http://[::1]/"}
	kept, dropped := DropInternal(ctx, "https://93.184.216.34/sitemap.xml", pages)
	if !reflect.DeepEqual(kept, pages[:1]) || !reflect.DeepEqual(dropped, pages[1:]) {
		t.Errorf("from a public sitemap: kept %v, dropped %v", kept, dropped)
	}
	if kept, dropped = DropInternal(ctx, "http://localhost/sitemap.xml", pages); len(kept) != len(pages) || len(dropped) != 0 {
		t.Errorf("from a local sitemap: kept %v, dropped %v", kept, dropped)
	}
}

func TestASweepIsPublicOrPrivateNotBoth(t *testing.T) {
	const public = "https://93.184.216.34/"
	for _, c := range []struct {
		urls []string
		ok   bool
	}{
		{[]string{public, "https://1.1.1.1/"}, true},
		{[]string{"http://localhost:3000/", "http://10.0.0.7/"}, true},
		{[]string{public, "http://localhost:3000/"}, false},
		{[]string{"http://192.168.1.1/", public}, false},
	} {
		if err := oneSide(t.Context(), c.urls); (err == nil) != c.ok {
			t.Errorf("%v: %v, want allowed %v", c.urls, err, c.ok)
		}
	}
	if _, err := Run(t.Context(), Config{URLs: []string{public, "http://localhost:1/"}, Browser: "chrome"}); err == nil || !strings.Contains(err.Error(), "separately") {
		t.Errorf("a mixed sweep started: %v", err)
	}
}
