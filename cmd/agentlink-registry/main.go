package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"agentlink/internal/regserver"
)

const defaultListen = "127.0.0.1:18670"

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "registry service failed")
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) (runErr error) {
	flags := flag.NewFlagSet("agentlink-registry", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", "", "SQLite database path")
	listenAddr := flags.String("listen", defaultListen, "IPv4 listen address")
	loopback := flags.Bool("loopback", false, "allow loopback announcements and ephemeral loopback testing")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *dbPath == "" {
		return errors.New("invalid arguments")
	}
	addr, err := validateListen(*listenAddr, *loopback)
	if err != nil {
		return err
	}
	store, err := regserver.Open(*dbPath, *loopback)
	if err != nil {
		return err
	}
	defer func() {
		if err := store.Close(); runErr == nil && err != nil {
			runErr = err
		}
	}()
	listener, err := net.Listen("tcp4", addr.String())
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler:           regserver.NewHandler(store),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       7 * time.Second,
		WriteTimeout:      7 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	if *loopback {
		_, _ = fmt.Fprintf(stdout, "http://127.0.0.1:%d\n", listener.Addr().(*net.TCPAddr).Port)
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	if *loopback {
		eof := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, stdin)
			close(eof)
		}()
		select {
		case <-eof:
		case <-stop:
		case err := <-serveErr:
			if !errors.Is(err, http.ErrServerClosed) {
				return err
			}
		}
	} else {
		select {
		case <-stop:
		case err := <-serveErr:
			if !errors.Is(err, http.ErrServerClosed) {
				return err
			}
		}
	}
	shutdownCtx, cancel := timeBoundedContext(5 * time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return err
	}
	return nil
}

func validateListen(raw string, loopback bool) (netip.AddrPort, error) {
	if strings.TrimSpace(raw) != raw {
		return netip.AddrPort{}, errors.New("invalid listen address")
	}
	addr, err := netip.ParseAddrPort(raw)
	if err != nil || !addr.Addr().Is4() || addr.Port() == 0 && !(loopback && addr.Addr().IsLoopback()) {
		return netip.AddrPort{}, errors.New("listen must be an IPv4 address and valid port")
	}
	if loopback && addr.Addr() != netip.MustParseAddr("127.0.0.1") {
		return netip.AddrPort{}, errors.New("loopback mode requires 127.0.0.1")
	}
	return addr, nil
}

func timeBoundedContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), timeout)
}
