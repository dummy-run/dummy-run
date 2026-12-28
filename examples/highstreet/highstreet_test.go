package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func body(t *testing.T, fixed bool, method, path string, form url.Values) string {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	NewHandler(fixed).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s: status %d", method, path, w.Code)
	}
	return w.Body.String()
}

func TestPlantedFaults(t *testing.T) {
	for _, c := range []struct{ name, path, faulty, fixed string }{
		{"shop: the pay control isn't a button", "/shop/checkout?tea=smoked", `<div class="pay"`, `<button>Pay £14.45</button>`},
		{"clinic: the help bar is stuck over the page", "/clinic/", "position:fixed", `<button>Confirm booking</button>`},
		{"rescue: monthly is already ticked", "/rescue/", `value="yes" checked>`, `value="yes">Give this amount every month`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if b := body(t, false, "GET", c.path, nil); !strings.Contains(b, c.faulty) {
				t.Errorf("the fault is missing: no %q", c.faulty)
			}
			b := body(t, true, "GET", c.path, nil)
			if strings.Contains(b, c.faulty) || !strings.Contains(b, c.fixed) {
				t.Errorf("-fixed still has %q or lacks %q", c.faulty, c.fixed)
			}
		})
	}
}

func TestOutcomes(t *testing.T) {
	for _, c := range []struct {
		path string
		form url.Values
		want string
	}{
		{"/shop/order", url.Values{"tea": {"smoked"}}, "You paid £14.45"},
		{"/clinic/book", url.Values{"slot": {"1:30pm"}}, "at 1:30pm on"},
		{"/rescue/give", url.Values{"amount": {"10"}, "regular": {"yes"}}, "£10 a month"},
		{"/rescue/give", url.Values{"amount": {"10"}}, "gift of £10. We"},
	} {
		if b := body(t, false, "POST", c.path, c.form); !strings.Contains(b, c.want) {
			t.Errorf("%s: no %q", c.path, c.want)
		}
	}
}

func TestUnknownChoicesAreRefused(t *testing.T) {
	for path, form := range map[string]url.Values{
		"/shop/order": {"tea": {"coffee"}}, "/clinic/book": {"slot": {"midnight"}}, "/rescue/give": {"amount": {"1000"}},
	} {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		NewHandler(false).ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d", path, w.Code)
		}
	}
}

// The visitors in cast/ are the library's own, except that they may press the final button, because
// nothing on these sites is real.
func TestVisitorsMatchTheLibrary(t *testing.T) {
	const library = "- I only read. I may type into a field and I never press the final submit button."
	const here = "- This is a made-up site where nothing is real, so I fill in forms and press the final button, as I would at home."
	for _, id := range []string{"keyboard-only-user", "large-text-phone", "first-time-visitor"} {
		for _, name := range []string{"profile.md", "prompt.md"} {
			want, err := os.ReadFile(filepath.Join("..", "..", "casts", "library", id, name))
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join("cast", id, name))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != strings.Replace(string(want), library, here, 1) {
				t.Errorf("cast/%s/%s no longer matches the library", id, name)
			}
		}
	}
}
