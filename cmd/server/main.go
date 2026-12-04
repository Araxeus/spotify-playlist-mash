package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Araxeus/spotify-playlist-mash/internal/api"
	"github.com/Araxeus/spotify-playlist-mash/internal/db"
	"github.com/Araxeus/spotify-playlist-mash/internal/spotify"
	"github.com/Araxeus/spotify-playlist-mash/internal/syncer"
	"github.com/Araxeus/spotify-playlist-mash/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	addr := flag.String("addr", envOr("MASH_ADDR", ":8080"), "HTTP listen address")
	dbPath := flag.String("db", envOr("MASH_DB", "./data/mash.db"), "SQLite database path")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	password := os.Getenv("MASH_PASSWORD")

	if dir := filepath.Dir(*dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatalf("create db dir: %v", err)
		}
	}

	database, err := db.Open(*dbPath)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer database.Close()

	_, port, err := net.SplitHostPort(*addr)
	if err != nil || port == "" {
		port = "8080"
	}
	defaultRedirectURI := "http://127.0.0.1:" + port + "/api/auth/callback"

	spClient := spotify.NewClient(database)
	sy := syncer.New(database, spClient)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	syncerDone := make(chan struct{})
	go func() {
		sy.Run(ctx)
		close(syncerDone)
	}()

	mux := http.NewServeMux()
	apiServer := api.NewServer(ctx, database, spClient, sy, defaultRedirectURI)
	apiServer.Version = version
	apiServer.RegisterRoutes(mux)

	distFS, err := web.DistFS()
	if err != nil {
		log.Fatalf("load embedded web dist: %v", err)
	}
	mux.Handle("/", spaHandler(distFS))

	srv := &http.Server{
		Addr:              *addr,
		Handler:           api.Protect(mux, password),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		auth := "no password"
		if password != "" {
			auth = "password protected"
		}
		log.Printf("Spotify Playlist Mash %s listening on %s (db=%s, %s)", version, *addr, *dbPath, auth)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("Shutting down...")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	_ = srv.Shutdown(shutdownCtx)

	select {
	case <-syncerDone:
	case <-shutdownCtx.Done():
		log.Println("Syncer did not stop in time")
	}
}

const uiMissingPage = `<!doctype html><title>Spotify Playlist Mash</title>
<p>The web UI is not built into this binary. Run <code>bun install &amp;&amp; bun run build</code> in <code>web/</code>, then rebuild the Go binary.</p>`

func spaHandler(distFS fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(distFS))
	_, indexErr := fs.Stat(distFS, "index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		if indexErr != nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(uiMissingPage))
			return
		}
		clean := strings.TrimPrefix(filepath.ToSlash(r.URL.Path), "/")
		if clean == "" {
			clean = "index.html"
		}
		if f, err := distFS.Open(clean); err == nil {
			_ = f.Close()
			fileServer.ServeHTTP(w, r)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/"
		fileServer.ServeHTTP(w, r2)
	})
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
