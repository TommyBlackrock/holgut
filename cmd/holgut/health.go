package main

import (
	"context"
	"errors"
	"flag"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
	"github.com/TommyBlackrock/holgut/internal/config"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func (a app) runHealth(ctx context.Context, args []string) int {
	addr := "127.0.0.1:8081"
	timeout := holgut.DefaultHealthTimeout
	cfg, rest, err := config.Load(config.LoadOptions{
		Args: args, RequireDSN: true, LookupEnv: a.lookupEnv,
		RegisterFlags: func(fs *flag.FlagSet) {
			fs.StringVar(&addr, "health-addr", addr, "HTTP listen address")
			fs.DurationVar(&timeout, "health-timeout", timeout, "maximum readiness check duration")
		},
	})
	if errors.Is(err, flag.ErrHelp) || (len(args) == 1 && args[0] == "help") {
		a.printUsage()
		return exitSuccess
	}
	_, port, addrErr := net.SplitHostPort(addr)
	_, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || len(rest) != 0 || cfg.MigrationsType != config.MigrationTypeSQL || cfg.MigrationsDir == "" ||
		addrErr != nil || portErr != nil || timeout <= 0 || timeout > 30*time.Second {
		writeln(a.stderr, "usage error: health requires SQL migrations, a DSN, a valid --health-addr, and --health-timeout in (0s, 30s]")
		return exitUsage
	}
	db, err := postgres.OpenPool(cfg.DSN)
	if err != nil {
		writeln(a.stderr, "health: invalid database connection settings")
		return exitUsage
	}
	defer func() {
		if err := db.Close(); err != nil {
			writeln(a.stderr, "health: could not close database pool")
		}
	}()
	db.SetMaxOpenConns(1)
	m, err := holgut.New(db, holgut.Options{
		MigrationsDir: cfg.MigrationsDir, AllowNonUTF8: !cfg.ValidateUTF8,
		ExpectedDatabase: cfg.ExpectedDatabase, ExpectedSchema: cfg.ExpectedSchema, Tracer: a.tracer,
	})
	if err != nil {
		writeln(a.stderr, "health: could not configure migrations")
		return exitError
	}
	return a.serveHealth(ctx, addr, timeout, m.HealthHandler(timeout))
}

func (a app) serveHealth(ctx context.Context, addr string, timeout time.Duration, handler http.Handler) int {
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			return exitSuccess
		}
		writeln(a.stderr, "health: could not open HTTP listener")
		return exitError
	}
	srv := &http.Server{
		Handler:           handler,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      timeout + 2*time.Second,
		IdleTimeout:       15 * time.Second,
	}
	writef(a.stderr, "health: listening on %s\n", listener.Addr())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	select {
	case err := <-done:
		return a.healthServeResult(err)
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			writeln(a.stderr, "health: graceful shutdown timed out")
			if err := srv.Close(); err != nil {
				writeln(a.stderr, "health: could not close HTTP connections")
			}
		}
		return a.healthServeResult(<-done)
	}
}

func (a app) healthServeResult(err error) int {
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		writeln(a.stderr, "health: HTTP listener stopped unexpectedly")
		return exitError
	}
	return exitSuccess
}
