package page_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dummy-run/dummy-run/internal/egress"
	"github.com/dummy-run/dummy-run/internal/page"
)

const workerPage = `<!doctype html><html lang="en"><title>Offline</title><main><h1>Offline</h1><p id="state">waiting</p></main>
<script>navigator.serviceWorker.register('/sw.js').then(() => navigator.serviceWorker.ready)
  .then(() => { document.getElementById('state').textContent = 'ready'; });</script></html>`

// Chrome never says that the request for a service worker's script finished. A step must not wait for it.
func TestAServiceWorkerDoesNotSlowLaterSteps(t *testing.T) {
	v := os.Getenv("DUMMYRUN_BROWSERS")
	if v == "" {
		t.Skip("set DUMMYRUN_BROWSERS=chrome,firefox to run the browser tests")
	}
	for _, browser := range strings.Split(v, ",") {
		t.Run(browser, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/":
					w.Header().Set("Content-Type", "text/html")
					_, _ = io.WriteString(w, workerPage)
				case "/sw.js":
					w.Header().Set("Content-Type", "text/javascript")
					_, _ = io.WriteString(w, "self.addEventListener('fetch', () => {});")
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			t.Cleanup(cancel)
			p, err := page.Open(ctx, page.Options{Browser: browser, Egress: egress.Anything(), Headless: true, Width: 1200, Height: 800,
				Hosts: []string{"127.0.0.1"}})
			if err != nil {
				t.Fatalf("open %s: %v", browser, err)
			}
			t.Cleanup(p.Close)
			if o := p.Visit(ctx, srv.URL+"/"); o.Error != "" {
				t.Fatalf("visit: %s", o.Error)
			}
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
				v, err := p.Conn().Evaluate(ctx, p.Context(), "document.getElementById('state').textContent")
				if s, _ := v.String(); err == nil && s == "ready" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the service worker never became ready, so this test proves nothing")
				}
			}
			// The quickest of three, so a busy machine doesn't fail the test. Without the fix every one takes 5 seconds.
			quickest := time.Hour
			for range 3 {
				start := time.Now()
				if o := p.Scroll(ctx, "down"); o.Error != "" {
					t.Fatalf("scroll: %s", o.Error)
				}
				quickest = min(quickest, time.Since(start))
			}
			t.Logf("quickest step: %s", quickest.Round(time.Millisecond))
			if quickest > 4*time.Second {
				t.Errorf("a step took %s once the page had a service worker", quickest.Round(time.Millisecond))
			}
		})
	}
}
