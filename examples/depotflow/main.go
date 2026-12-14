package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
)

// Command is the shared request shape used by the ledger, domain, and report layers.
type Command struct {
	Kind, Key, ID, Src, Dst, SKU string
	Qty                          int
}

type apiLedger interface {
	run(Command) (any, int, error)
}

type apiServer struct{ ledger apiLedger }

var apiIdentifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}$`)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	dbPath := flag.String("db", "", "SQLite database path")
	flag.Parse()
	if flag.NArg() != 0 || *dbPath == "" {
		fmt.Fprintln(os.Stderr, "usage: depotflow --addr 127.0.0.1:0 --db <path>")
		os.Exit(2)
	}
	if err := apiValidateListenAddr(*addr); err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	defer ln.Close()
	ledger, err := openLedger(*dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer ledger.Close()
	fmt.Printf("http://%s\n", ln.Addr().String())
	if err := http.Serve(ln, apiServer{ledger: ledger}); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func (s apiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && (r.URL.RawQuery != "" || r.URL.ForceQuery) {
		apiWriteError(w, http.StatusBadRequest, errors.New("GET requests do not accept query parameters"))
		return
	}
	c, needsBody, status, err := apiRoute(r.Method, r.URL.Path)
	if err != nil {
		apiWriteError(w, status, err)
		return
	}
	if c.Kind == "health" {
		apiWriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if needsBody {
		if err := apiDecodeBody(w, r, &c); err != nil {
			apiWriteError(w, http.StatusBadRequest, err)
			return
		}
	}
	if err := apiValidate(c, needsBody); err != nil {
		apiWriteError(w, http.StatusBadRequest, err)
		return
	}
	response, code, err := s.ledger.run(c)
	if err != nil {
		apiWriteError(w, code, err)
		return
	}
	apiWriteJSON(w, code, response)
}

func apiRoute(method, path string) (Command, bool, int, error) {
	if path == "/health" {
		if method != http.MethodGet {
			return Command{}, false, http.StatusMethodNotAllowed, errors.New("method not allowed")
		}
		return Command{Kind: "health"}, false, 0, nil
	}
	if path == "/receipts" || path == "/transfers" {
		if method != http.MethodPost {
			return Command{}, false, http.StatusMethodNotAllowed, errors.New("method not allowed")
		}
		kind := "receipt"
		if path == "/transfers" {
			kind = "reserve"
		}
		return Command{Kind: kind}, true, 0, nil
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if path == "/events" || (len(parts) == 2 && parts[0] == "events" && parts[1] != "") {
		if method != http.MethodGet {
			return Command{}, false, http.StatusMethodNotAllowed, errors.New("method not allowed")
		}
		if path == "/events" {
			return Command{Kind: "events"}, false, 0, nil
		}
		return Command{Kind: "events", SKU: parts[1]}, false, 0, nil
	}
	if len(parts) == 2 && parts[0] == "transfers" && parts[1] != "" {
		if method != http.MethodGet {
			return Command{}, false, http.StatusMethodNotAllowed, errors.New("method not allowed")
		}
		return Command{Kind: "transfer", ID: parts[1]}, false, 0, nil
	}
	if len(parts) == 3 && parts[0] == "transfers" && parts[1] != "" {
		if parts[2] != "dispatch" && parts[2] != "receive" && parts[2] != "cancel" {
			return Command{}, false, http.StatusNotFound, errors.New("resource not found")
		}
		if method != http.MethodPost {
			return Command{}, false, http.StatusMethodNotAllowed, errors.New("method not allowed")
		}
		kind := map[string]string{"dispatch": "dispatch", "receive": "receive", "cancel": "cancel"}[parts[2]]
		if kind == "" {
			return Command{}, false, http.StatusNotFound, errors.New("resource not found")
		}
		return Command{Kind: kind, ID: parts[1]}, true, 0, nil
	}
	if method == http.MethodGet {
		switch {
		case len(parts) == 3 && parts[0] == "stock":
			if parts[1] == "" || parts[2] == "" {
				break
			}
			return Command{Kind: "stock", Src: parts[1], SKU: parts[2]}, false, 0, nil
		case len(parts) == 2 && parts[0] == "summary":
			return Command{Kind: "summary", SKU: parts[1]}, false, 0, nil
		}
	}
	if path == "/events" || (len(parts) == 3 && parts[0] == "stock") || (len(parts) == 2 && parts[0] == "summary") {
		return Command{}, false, http.StatusMethodNotAllowed, errors.New("method not allowed")
	}
	if strings.HasPrefix(path, "/receipts") || strings.HasPrefix(path, "/transfers") || strings.HasPrefix(path, "/stock") || strings.HasPrefix(path, "/summary") || path == "/events" {
		if method != http.MethodGet && method != http.MethodPost {
			return Command{}, false, http.StatusMethodNotAllowed, errors.New("method not allowed")
		}
	}
	return Command{}, false, http.StatusNotFound, errors.New("resource not found")
}

func apiDecodeBody(w http.ResponseWriter, r *http.Request, c *Command) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	opening, err := dec.Token()
	if err != nil {
		return errors.New("invalid JSON body")
	}
	if opening != json.Delim('{') {
		return errors.New("JSON body must be an object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return errors.New("invalid JSON body")
		}
		name, ok := token.(string)
		if !ok {
			return errors.New("JSON object keys must be strings")
		}
		if _, exists := fields[name]; exists {
			return fmt.Errorf("duplicate field %s", name)
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return errors.New("invalid JSON body")
		}
		fields[name] = raw
	}
	closing, err := dec.Token()
	if err != nil || closing != json.Delim('}') {
		return errors.New("invalid JSON body")
	}
	allowed := make(map[string]bool)
	for _, name := range apiRequiredFields(c.Kind) {
		allowed[name] = true
	}
	for name := range fields {
		if !allowed[name] {
			return fmt.Errorf("unknown field %s", name)
		}
	}
	for name, dst := range map[string]*string{"key": &c.Key, "id": &c.ID, "src": &c.Src, "dst": &c.Dst, "sku": &c.SKU} {
		if raw, ok := fields[name]; ok {
			if err := json.Unmarshal(raw, dst); err != nil {
				return fmt.Errorf("%s must be a string", name)
			}
		}
	}
	if raw, ok := fields["qty"]; ok {
		if err := json.Unmarshal(raw, &c.Qty); err != nil {
			return errors.New("qty must be an integer")
		}
	}
	for _, name := range apiRequiredFields(c.Kind) {
		if _, ok := fields[name]; !ok {
			return fmt.Errorf("missing required field %s", name)
		}
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain one JSON object")
	}
	return nil
}

func apiRequiredFields(kind string) []string {
	switch kind {
	case "receipt":
		return []string{"key", "src", "sku", "qty"}
	case "reserve":
		return []string{"key", "id", "src", "dst", "sku", "qty"}
	default:
		return []string{"key"}
	}
}

func apiValidate(c Command, hasBody bool) error {
	if c.Kind == "health" {
		return nil
	}
	if c.Kind == "events" && c.SKU == "" {
		return nil
	}
	values := map[string]string{}
	switch c.Kind {
	case "receipt":
		values["key"], values["src"], values["sku"] = c.Key, c.Src, c.SKU
	case "reserve":
		values["key"], values["id"], values["src"], values["dst"], values["sku"] = c.Key, c.ID, c.Src, c.Dst, c.SKU
	case "dispatch", "receive", "cancel":
		values["key"], values["id"] = c.Key, c.ID
	case "transfer":
		values["id"] = c.ID
	case "stock":
		values["src"], values["sku"] = c.Src, c.SKU
	case "summary":
		values["sku"] = c.SKU
	case "events":
		values["sku"] = c.SKU
	}
	for name, value := range values {
		if !apiIdentifier.MatchString(value) {
			return fmt.Errorf("invalid %s", name)
		}
	}
	if hasBody && (c.Kind == "receipt" || c.Kind == "reserve") && (c.Qty < 1 || c.Qty > 1000000) {
		return errors.New("qty must be between 1 and 1000000")
	}
	if c.Kind == "reserve" && c.Src == c.Dst {
		return errors.New("src and dst must differ")
	}
	return nil
}

func apiValidateListenAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid listen address: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("listen address must use a loopback IP")
	}
	return nil
}

func apiWriteError(w http.ResponseWriter, status int, err error) {
	if status == 0 {
		status = http.StatusInternalServerError
	}
	apiWriteJSON(w, status, map[string]string{"error": err.Error()})
}

func apiWriteJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
