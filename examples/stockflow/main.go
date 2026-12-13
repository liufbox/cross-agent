package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const maxRequestBytes = 64 << 10

var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type stockStore interface {
	apply(kind, key, id, sku string, qty int) (any, int, error)
	get(kind, id string) (any, int, error)
}

type input struct {
	Key string `json:"key"`
	ID  string `json:"id,omitempty"`
	SKU string `json:"sku,omitempty"`
	Qty int    `json:"qty,omitempty"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("stockflow", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "127.0.0.1:0", "loopback HTTP listen address")
	dbPath := fs.String("db", "", "SQLite database file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *dbPath == "" {
		return errors.New("usage: stockflow --addr 127.0.0.1:0 --db path")
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil || host != "127.0.0.1" {
		return errors.New("address must use 127.0.0.1 and a port")
	}
	s, err := openStore(*dbPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer s.Close()
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	if _, err := fmt.Fprintf(stdout, "http://%s\n", listener.Addr().String()); err != nil {
		return err
	}
	server := &http.Server{Handler: newHandler(s), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return err
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func newHandler(s stockStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			if r.Method != http.MethodGet {
				methodNotAllowed(w)
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
		if r.URL.Path == "/stock" {
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			var in input
			fields, ok := readInput(w, r, &in)
			if !ok {
				return
			}
			if !onlyFields(fields, "key", "sku", "qty") || !validToken(in.Key) || !validToken(in.SKU) || !validQty(in.Qty) {
				badRequest(w)
				return
			}
			applyStore(w, s, "stock", in.Key, "", in.SKU, in.Qty)
			return
		}
		if r.URL.Path == "/orders" {
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			var in input
			fields, ok := readInput(w, r, &in)
			if !ok {
				return
			}
			if !onlyFields(fields, "key", "id", "sku", "qty") || !validToken(in.Key) || !validToken(in.ID) || !validToken(in.SKU) || !validQty(in.Qty) {
				badRequest(w)
				return
			}
			applyStore(w, s, "reserve", in.Key, in.ID, in.SKU, in.Qty)
			return
		}
		if kind, id, ok := orderMutationPath(r.URL.Path); ok {
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			var in input
			fields, ok := readInput(w, r, &in)
			if !ok {
				return
			}
			if !onlyFields(fields, "key") || !validToken(id) || !validToken(in.Key) {
				badRequest(w)
				return
			}
			applyStore(w, s, kind, in.Key, id, "", 0)
			return
		}
		if r.Method == http.MethodGet {
			if id, ok := pathValue(r.URL.Path, "/stock/"); ok {
				if !validToken(id) {
					badRequest(w)
					return
				}
				getStore(w, s, "stock", id)
				return
			}
			if id, ok := pathValue(r.URL.Path, "/orders/"); ok {
				if !validToken(id) {
					badRequest(w)
					return
				}
				getStore(w, s, "order", id)
				return
			}
			if r.URL.Path == "/events" {
				getStore(w, s, "events", "")
				return
			}
		}
		if knownPath(r.URL.Path) {
			methodNotAllowed(w)
		} else {
			writeError(w, http.StatusNotFound, "not found")
		}
	})
}

func readInput(w http.ResponseWriter, r *http.Request, dst *input) (map[string]json.RawMessage, bool) {
	mediaType, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaErr != nil || mediaType != "application/json" {
		badRequest(w)
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		badRequest(w)
		return nil, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		badRequest(w)
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		badRequest(w)
		return nil, false
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		badRequest(w)
		return nil, false
	}
	return fields, true
}

func onlyFields(fields map[string]json.RawMessage, allowed ...string) bool {
	set := make(map[string]struct{}, len(allowed))
	for _, field := range allowed {
		set[field] = struct{}{}
	}
	for field := range fields {
		if _, ok := set[field]; !ok {
			return false
		}
	}
	return true
}

func orderMutationPath(path string) (string, string, bool) {
	parts := strings.Split(path, "/")
	if len(parts) != 4 || parts[0] != "" || parts[1] != "orders" {
		return "", "", false
	}
	switch parts[3] {
	case "cancel":
		return "cancel", parts[2], true
	case "ship":
		return "ship", parts[2], true
	default:
		return "", "", false
	}
}

func pathValue(path, prefix string) (string, bool) {
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	value := strings.TrimPrefix(path, prefix)
	if value == "" || strings.Contains(value, "/") {
		return "", false
	}
	return value, true
}

func knownPath(path string) bool {
	if path == "/health" || path == "/stock" || path == "/orders" || path == "/events" {
		return true
	}
	if _, ok := pathValue(path, "/stock/"); ok {
		return true
	}
	if _, ok := pathValue(path, "/orders/"); ok {
		return true
	}
	_, _, ok := orderMutationPath(path)
	return ok
}

func validToken(value string) bool { return tokenPattern.MatchString(value) }
func validQty(qty int) bool        { return qty >= 1 && qty <= 1_000_000 }

func applyStore(w http.ResponseWriter, s stockStore, kind, key, id, sku string, qty int) {
	value, status, err := s.apply(kind, key, id, sku, qty)
	writeStoreResult(w, value, status, err)
}
func getStore(w http.ResponseWriter, s stockStore, kind, id string) {
	value, status, err := s.get(kind, id)
	writeStoreResult(w, value, status, err)
}
func writeStoreResult(w http.ResponseWriter, value any, status int, err error) {
	if err != nil {
		if status < 400 || status > 599 {
			status = http.StatusInternalServerError
		}
		writeError(w, status, err.Error())
		return
	}
	if status < 200 || status >= 300 {
		writeError(w, http.StatusInternalServerError, "request failed")
		return
	}
	writeJSON(w, status, value)
}
func badRequest(w http.ResponseWriter) { writeError(w, http.StatusBadRequest, "invalid request") }
func methodNotAllowed(w http.ResponseWriter) {
	w.Header().Set("Allow", "GET, POST")
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
