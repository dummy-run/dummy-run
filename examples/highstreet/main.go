// High Street is three small made-up sites in one program: a tea shop, a physio clinic and a
// hedgehog rescue. Each has one planted fault that looks fine to most people and stops one visitor.
// The home page of dummyrun.dev shows real runs on them. With -fixed the faults are gone.
package main

import (
	"embed"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"time"
)

//go:embed pages/*.html
var pageFiles embed.FS

var pages = template.Must(template.ParseFS(pageFiles, "pages/*.html"))

// Tea is one thing the shop sells. Price is in pence.
type Tea struct {
	ID, Name, Note string
	Price          int
}

// Pounds formats the price for the page.
func (t Tea) Pounds() string { return pounds(t.Price) }

// Total is the price with delivery.
func (t Tea) Total() string { return pounds(t.Price + delivery) }

const delivery = 295

func pounds(pence int) string { return fmt.Sprintf("£%d.%02d", pence/100, pence%100) }

var teas = []Tea{
	{"breakfast", "Early Shift", "A strong breakfast tea for before the sun is up.", 850},
	{"smoked", "Bonfire Night", "Smoky, dark and good with cheese on toast.", 1150},
	{"mint", "Garden Wall", "Peppermint and nettle. No caffeine.", 725},
}

var slots = []string{"9:15am", "10:45am", "1:30pm", "4:00pm"}

// view is everything a page can show.
type view struct {
	Fixed   bool
	Teas    []Tea
	Tea     Tea
	Slots   []string
	Slot    string
	Amount  string
	Monthly bool
}

// NewHandler serves the three sites. fixed turns every planted fault off.
func NewHandler(fixed bool) http.Handler {
	mux := http.NewServeMux()
	show := func(w http.ResponseWriter, name string, v view) {
		v.Fixed = fixed
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := pages.ExecuteTemplate(w, name, v); err != nil {
			log.Print(err)
		}
	}
	page := func(name string, v view) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { show(w, name, v) }
	}
	mux.HandleFunc("GET /{$}", page("index.html", view{}))

	mux.HandleFunc("GET /shop/{$}", page("shop.html", view{Teas: teas}))
	mux.HandleFunc("GET /shop/checkout", func(w http.ResponseWriter, r *http.Request) {
		if t, ok := findTea(r.FormValue("tea")); ok {
			show(w, "shop-checkout.html", view{Tea: t})
			return
		}
		http.Redirect(w, r, "/shop/", http.StatusSeeOther)
	})
	mux.HandleFunc("POST /shop/order", func(w http.ResponseWriter, r *http.Request) {
		if t, ok := findTea(r.FormValue("tea")); ok {
			show(w, "shop-done.html", view{Tea: t})
			return
		}
		http.Error(w, "We don't sell that tea.", http.StatusBadRequest)
	})

	mux.HandleFunc("GET /clinic/{$}", page("clinic.html", view{Slots: slots}))
	mux.HandleFunc("POST /clinic/book", func(w http.ResponseWriter, r *http.Request) {
		for _, s := range slots {
			if s == r.FormValue("slot") {
				show(w, "clinic-done.html", view{Slot: s})
				return
			}
		}
		http.Error(w, "Choose one of the times shown.", http.StatusBadRequest)
	})

	mux.HandleFunc("GET /rescue/{$}", page("rescue.html", view{}))
	mux.HandleFunc("POST /rescue/give", func(w http.ResponseWriter, r *http.Request) {
		switch a := r.FormValue("amount"); a {
		case "5", "10", "25":
			show(w, "rescue-done.html", view{Amount: a, Monthly: r.FormValue("regular") == "yes"})
		default:
			http.Error(w, "Choose £5, £10 or £25.", http.StatusBadRequest)
		}
	})
	return mux
}

func findTea(id string) (Tea, bool) {
	for _, t := range teas {
		if t.ID == id {
			return t, true
		}
	}
	return Tea{}, false
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "address to listen on")
	fixed := flag.Bool("fixed", false, "serve the sites without their planted faults")
	flag.Parse()
	srv := &http.Server{Addr: *addr, Handler: NewHandler(*fixed), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("high street on http://%s (fixed: %v)", *addr, *fixed)
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
