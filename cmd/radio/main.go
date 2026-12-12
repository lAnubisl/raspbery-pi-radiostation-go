package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"radio/internal/radio"
)

func run() error {
	c, err := radio.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	level := slog.LevelInfo
	if c.LogLevel == "debug" {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	station, err := radio.LoadStation(ctx, c, log)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	ln, err := net.Listen("tcp", c.ListenAddr)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: station.Handler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 * 1024}
	streamDone := make(chan error, 1)
	serverDone := make(chan error, 1)
	go func() { streamDone <- station.Run(ctx) }()
	go func() { serverDone <- server.Serve(ln) }()
	log.Info("radio started", "address", ln.Addr(), "tracks", station.Status().Tracks, "mode", c.Mode)
	select {
	case <-ctx.Done():
		err = nil
	case err = <-streamDone:
		if errors.Is(err, context.Canceled) {
			err = nil
		}
	case err = <-serverDone:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	}
	cancel()
	station.Stop()
	// Close terminates long-lived and stalled responses; Shutdown alone would wait.
	server.Close()
	log.Info("radio stopped")
	return err
}
func main() {
	if err := run(); err != nil {
		slog.Error("radio failed", "reason", err)
		os.Exit(1)
	}
}
