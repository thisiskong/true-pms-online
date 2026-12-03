// Command tsdb is the Go implementation of the tsdb service (see ../../DESIGN.md).
//
//	tsdb [serve] [--listen :8080]     run the HTTP API
//	tsdb migrate [--database NAME]    create or upgrade the ClickHouse schema (sql/*.sql, embedded)
//	tsdb healthcheck [--url URL]      exit 0 if GET /api/health answers 200 (container HEALTHCHECK)
//
// Settings come from the environment and ./.env (see .env.example).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"true-pms-online/service/tsdb/internal/api"
	"true-pms-online/service/tsdb/internal/config"
	"true-pms-online/service/tsdb/internal/store"
)

func main() {
	cmd, args := "serve", os.Args[1:]
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(args)
	case "migrate":
		err = migrate(args)
	case "healthcheck":
		err = healthcheck(args)
	default:
		err = fmt.Errorf("unknown command %q (serve, migrate, healthcheck)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tsdb:", err)
		os.Exit(1)
	}
}

func serve(args []string) error {
	s, err := config.Load()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", s.Listen, "listen address")
	_ = fs.Parse(args)

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var ch *store.ClickHouse
	var ot *store.OpenTSDB
	if s.Backend == "opentsdb" {
		if ot, err = store.OpenOpenTSDB(s); err != nil {
			return err
		}
		defer ot.Close()
	} else {
		if ch, err = store.OpenClickHouse(s, s.CHDatabase); err != nil {
			return err
		}
		defer ch.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := ch.Ping(ctx); err != nil {
			log.Warn("clickhouse not reachable yet; /api/health reports degraded until it is", "addr", s.CHAddr, "err", err)
		}
		cancel()
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           api.New(s, ch, ot, log),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No read/write timeout: an ingest body may take minutes to stream.
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("tsdb listening", "addr", *listen, "backend", s.Backend, "database", s.Database())
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func migrate(args []string) error {
	s, err := config.Load()
	if err != nil {
		return err
	}
	if s.Backend == "opentsdb" {
		return errors.New("nothing to migrate: TSDB_BACKEND=opentsdb stores no data in this service")
	}
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	db := fs.String("database", s.CHDatabase, "ClickHouse database to create or upgrade")
	_ = fs.Parse(args)
	// The database may not exist yet: connect to "default".
	ch, err := store.OpenClickHouse(s, "default")
	if err != nil {
		return err
	}
	defer ch.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	return ch.Migrate(ctx, *db, func(msg string) { fmt.Println(msg) })
}

func healthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	url := fs.String("url", "http://127.0.0.1:8080/api/health", "health endpoint")
	_ = fs.Parse(args)
	c := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: nil}}
	resp, err := c.Get(*url)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("health: HTTP %d", resp.StatusCode)
	}
	return nil
}
