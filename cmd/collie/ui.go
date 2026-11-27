package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const defaultUIAddr = "127.0.0.1:8765"

// runUICommand starts a local TCP HTTP server that reverse-proxies requests to
// the Collie service's Unix domain socket.
func runUICommand(paths runtimePaths, args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runUICommandWithContext(ctx, paths, args)
}

func runUICommandWithContext(ctx context.Context, paths runtimePaths, args []string, onReady ...func(string)) error {
	flags := flag.NewFlagSet("ui", flag.ContinueOnError)
	addr := flags.String("addr", defaultUIAddr, "local TCP address to listen on")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if len(flags.Args()) > 0 {
		return fmt.Errorf("usage: collie ui [--addr <host:port>]")
	}

	if !socketResponsive(paths.socket) {
		return fmt.Errorf("service did not answer on the socket (%s); start it with `collie up -d`", paths.socket)
	}

	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *addr, err)
	}
	defer listener.Close()

	target, err := url.Parse("http://collie")
	if err != nil {
		return err
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", paths.socket)
		},
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport

	server := &http.Server{Handler: proxy}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(listener)
	}()

	boundAddr := listener.Addr().String()
	fmt.Printf("collie ui listening on http://%s\n", boundAddr)
	for _, fn := range onReady {
		if fn != nil {
			fn(boundAddr)
		}
	}

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := server.Shutdown(shutdownCtx)
		transport.CloseIdleConnections()
		return err
	}
}
