package main

import (
	"embed"
	"encoding/json"
	"html/template"
	"log"
	"net/http"
	"runtime"
	"time"
)

//go:embed index.html app.css
var assets embed.FS

var version = "dev"

func handler() http.Handler {
	page := template.Must(template.ParseFS(assets, "index.html"))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; frame-ancestors 'none'")
		if err := page.Execute(w, nil); err != nil {
			log.Print(err)
		}
	})
	mux.HandleFunc("GET /assets/app.css", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "app.css")
	})
	mux.HandleFunc("GET /api/v1/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"version": version, "go": runtime.Version()}}); err != nil {
			log.Print(err)
		}
	})
	return mux
}

func main() {
	server := &http.Server{
		Addr: ":8080", Handler: handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	log.Printf("incus-wrapper %s (%s) listening on %s", version, runtime.Version(), server.Addr)
	log.Fatal(server.ListenAndServe())
}
