package main

import (
	"context"
	"embed"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

//go:embed web/index.html web/app.js web/style.css
var webFiles embed.FS

func main() {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", cfg.address)
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()

	now := time.Now()
	history, err := openHistory(cfg.dataFile, now.Add(-cfg.window))
	if err != nil {
		log.Fatal(err)
	}
	runner := newScheduler(cfg, newGateway(cfg.endpoint, gatewayTimeout), history, now)
	server := &http.Server{
		Handler:           &application{runner: runner},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		runner.loop(ctx)
	}()
	serverErrors := make(chan error, 1)
	go func() { serverErrors <- server.Serve(listener) }()
	log.Printf("降智检测记录页监听 %s%s，每轮间隔 %s", listener.Addr(), pagePath, cfg.interval)

	select {
	case err = <-serverErrors:
	case <-ctx.Done():
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if server.Shutdown(shutdown) != nil {
		_ = server.Close()
	}
	select {
	case <-finished:
	case <-shutdown.Done():
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
