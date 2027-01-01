package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func validateMetricsAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("expected a loopback host and numeric port")
	}
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("only loopback listeners are supported")
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return errors.New("expected a numeric port between 0 and 65535")
	}
	return nil
}

func serveMetrics(ctx context.Context, addr string, m *holgut.Metrics, stderr io.Writer) (string, func(), error) {
	// Resolve localhost ourselves so exposition cannot bind outside loopback.
	if host, port, _ := net.SplitHostPort(addr); host == "localhost" {
		addr = net.JoinHostPort("127.0.0.1", port)
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return "", nil, fmt.Errorf("listen for metrics: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", m.Handler())
	server := &http.Server{
		Handler: mux, ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 10 * time.Second,
	}
	done := make(chan error, 1)
	go func() {
		done <- server.Serve(listener)
	}()
	return listener.Addr().String(), func() {
		if err := server.Close(); err != nil {
			writeln(stderr, "could not close metrics server")
		}
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			writeln(stderr, "metrics server stopped unexpectedly")
		}
	}, nil
}
