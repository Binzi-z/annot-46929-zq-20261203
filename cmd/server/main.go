// Command server starts the furniture desk-configurator HTTP service using
// only the Go standard library. All catalog data is synthetic.
//
// Usage:
//
//	go run ./cmd/server [-addr 127.0.0.1:18080] [-catalog demo|cycle|large] [-large-n 200]
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"example.com/service-pilot/s10/internal/catalog"
	"example.com/service-pilot/s10/internal/service"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:18080", "HTTP listen address")
	catalogKind := flag.String("catalog", "demo", "initial catalog: demo (healthy mix) | cycle (contradictory 3-group loop) | large (many components)")
	largeN := flag.Int("large-n", 200, "component count for -catalog=large")
	flag.Parse()

	var cat *catalog.Catalog
	switch *catalogKind {
	case "demo":
		cat = catalog.NewDemoCatalog()
	case "cycle":
		cat = catalog.NewSampleTriangleCatalog()
	case "large":
		cat = catalog.NewLargeFixture(*largeN).Catalog
	default:
		log.Fatalf("unknown -catalog %q (want demo|cycle|large)", *catalogKind)
	}

	store := catalog.NewStore(cat)
	svc := service.New(store)
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           service.NewHandler(svc),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("desk-configurator listening on http://%s (catalog=%s version=%d, groups=%d edges=%d)",
			*addr, *catalogKind, store.Current().Version, len(cat.Groups), len(cat.Edges))
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutdown signal received; stopping HTTP server")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("graceful shutdown error: %v", err)
	}
}
