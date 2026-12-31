package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/guard"
	"github.com/htomi425/incus-wrapper/internal/terminal"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/htomi425/incus-wrapper/internal/auth"
	"github.com/htomi425/incus-wrapper/internal/config"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
)

//go:embed index.html login.html auth.js app.css
var assets embed.FS

var version = "dev"

func handler(access *auth.Service, pool *incuspool.Pool, logger *audit.Logger, ttl time.Duration, terminals *terminal.Service) http.Handler {
	page := template.Must(template.ParseFS(assets, "index.html"))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if err := page.Execute(w, access.Configured()); err != nil {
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
	mux.HandleFunc("GET /assets/auth.js", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "auth.js")
	})
	guard.New(pool, access, logger, ttl).Register(mux)
	terminals.Register(mux)
	return logger.Wrap(access.Handler(mux, template.Must(template.ParseFS(assets, "login.html"))))
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	path := flag.String("hosts", "", "path to external hosts YAML")
	var opts config.Options
	flag.BoolVar(&opts.DevAllowInsecureKeyPermissions, "dev-allow-insecure-key-permissions", false, "development only: allow loose client key permissions")
	var settings auth.Options
	flag.StringVar(&settings.UsersFile, "users", "", "path to external users YAML")
	flag.StringVar(&settings.PublicOrigin, "public-origin", "", "browser-facing HTTPS origin")
	flag.DurationVar(&settings.TTL, "session-ttl", 8*time.Hour, "absolute session lifetime")
	flag.BoolVar(&settings.OperatorCanDelete, "operator-can-delete", false, "allow operators to delete instances")
	proxy := flag.String("trusted-proxy", "", "exclusive login proxy IP that overwrites X-Real-IP")
	auditPath := flag.String("audit-log", "", "append-only JSONL file (default stdout)")
	ttl := flag.Duration("confirm-token-ttl", time.Minute, "confirmation lifetime")
	var limits terminal.Limits
	flag.DurationVar(&limits.Idle, "ws-idle-timeout", 30*time.Minute, "terminal input idle timeout")
	flag.IntVar(&limits.PerUser, "max-ws-sessions-per-user", 4, "pending and active terminals per user")
	flag.Parse()
	if limits.Idle <= 0 || limits.PerUser <= 0 {
		return errors.New("terminal limits must be positive")
	}
	if *ttl <= 0 {
		return errors.New("confirmation lifetime must be positive")
	}
	out := os.Stdout
	if *auditPath != "" {
		f, err := audit.Open(*auditPath)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		out = f
	}
	logger := audit.New(out)
	if *proxy != "" {
		ip, err := netip.ParseAddr(*proxy)
		if err != nil || ip.Zone() != "" {
			return errors.New("expected trusted proxy IP address")
		}
		settings.TrustedProxy = ip
	}
	access, err := auth.New(settings)
	if err != nil {
		return err
	}
	var hosts []config.Host
	if *path != "" {
		if opts.DevAllowInsecureKeyPermissions {
			log.Print("WARNING: development key permission override enabled")
		}
		hosts, err = config.LoadHosts(*path, opts)
		if err != nil {
			return err
		}
		log.Printf("validated %d configured hosts", len(hosts))
	}
	pool := incuspool.New(hosts, opts)
	defer pool.Close()
	for i, h := range hosts {
		go func() {
			_, err := pool.Hub(h.ID)
			if err != nil {
				log.Printf("hosts[%d]: %v", i, err)
				return
			}
			log.Printf("hosts[%d]: event hub started", i)
		}()
	}
	terminals := terminal.New(pool, access, logger, limits)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	server := &http.Server{
		BaseContext: func(net.Listener) context.Context { return ctx },
		Addr:        ":8080", Handler: handler(access, pool, logger, *ttl, terminals),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	log.Printf("incus-wrapper %s (%s) listening on %s", version, runtime.Version(), server.Addr)
	served := make(chan error, 1)
	go func() { served <- server.ListenAndServe() }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
		stop()
	}
	deadline, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return errors.Join(server.Shutdown(deadline), terminals.Drain(deadline))
}
