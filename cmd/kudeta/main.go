// SPDX-License-Identifier: AGPL-3.0-or-later
// Command kudeta starts the KUDETA backend: graph store, exploration engine and
// the JSON API the UI consumes.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/config"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/server"
)

// version is injected with -ldflags "-X main.version=<tag>"; local builds say dev.
var version = "dev"

const banner = `
  ______ ____  _____ _______ ______ __  __
 |  ____/ __ \|  __ \__   __|  ____|\ \/ /
 | |__ | |  | | |__) | | |  | |__   \  /
 |  __|| |  | |  _  /  | |  |  __|  /  \
 | |   | |__| | | \ \  | |  | |____/ /\ \
 |_|    \____/|_|  \_\ |_|  |______/_/  \_\
`

func printBanner(addr string) {
	fmt.Print(banner)
	fmt.Println("  autonomous offensive security rig")
	fmt.Printf("  %s · %s/%s · %s · %s\n\n", version, runtime.GOOS, runtime.GOARCH, runtime.Version(), addr)
}

func main() { os.Exit(run()) }

func run() int {
	addr := flag.String("addr", ":8787", "HTTP listen address")
	dataDir := flag.String("data", filepath.Join(config.BaseDir(), "data"), "data directory")
	proxy := flag.String("proxy", "127.0.0.1:8788", "traffic recording proxy address (empty disables)")
	flag.Parse()

	// The encryption key lives on the data volume (or arrives through
	// KUDETA_SECRET_KEY); resolve it before any store opens.
	keyPath := filepath.Join(*dataDir, "secret.key")
	if abs, err := filepath.Abs(keyPath); err == nil {
		keyPath = abs
	}
	db.SetSecretKeyPath(keyPath)

	server.BuildVersion = version
	printBanner(*addr)
	server.StartLogCapture()

	cfg := config.Path()
	if abs, err := filepath.Abs(cfg); err == nil {
		cfg = abs
	}
	if _, err := os.Stat(cfg); err == nil {
		log.Printf("[config] config file: %s", cfg)
	} else {
		log.Printf("[config] config file: %s (missing; only KUDETA_PG_DSN is read)", cfg)
	}

	sig, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, shutdown := shutdownContext(sig)
	defer shutdown(agent.AbortShutdown)

	if abs, err := filepath.Abs(*dataDir); err == nil {
		*dataDir = abs
	}

	mgr, err := server.NewManager(*dataDir, *proxy)
	if err != nil {
		log.Fatalf("open stores: %v", err)
	}
	defer mgr.Close()

	skills := config.SkillDir()
	if abs, err := filepath.Abs(skills); err == nil {
		skills = abs
	}
	log.Printf("[config] skill directory: %s", skills)

	srv := server.New(ctx, mgr, skills, *dataDir, config.BaseDir())
	httpSrv := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}

	go func() {
		log.Printf("KUDETA %s listening on %s (data=%s, workers=%d)", version, *addr, *dataDir, mgr.Workers())
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down…")
	stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(stop)
	return 0
}

// shutdownContext uses its own parent so the signal's plain Canceled cannot race
// ahead of the diagnostic AbortShutdown cause.
func shutdownContext(sig context.Context) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() {
		select {
		case <-sig.Done():
			cancel(agent.AbortShutdown)
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}
