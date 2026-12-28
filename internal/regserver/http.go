package regserver

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"agentlink/internal/directory"
)

const (
	maxRequestBytes      = 4096
	maxRotateInviteBytes = 16384
	requestTimeout       = 5 * time.Second
	maxSources           = 4096
	requestsPerMinute    = 600
)

type lookupRequest struct {
	Key string
	Pin string
}

type listMachinesRequest struct {
	TeamKey string
}

type listMachinesResponse struct {
	Machines []directory.MachineAnnouncement
}

type sourceLimit struct {
	start time.Time
	count int
}

type sourceLimiter struct {
	mu      sync.Mutex
	sources map[string]sourceLimit
}

func NewHandler(store *Store) http.Handler {
	limiter := &sourceLimiter{sources: make(map[string]sourceLimit)}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/publish", func(w http.ResponseWriter, r *http.Request) {
		if !preflight(w, r, limiter) {
			return
		}
		var announcement directory.Announcement
		if err := decodeStrict(w, r, &announcement); err != nil {
			writeError(w, http.StatusBadRequest)
			return
		}
		if err := store.Publish(announcement, time.Now()); err != nil {
			writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/v1/lookup", func(w http.ResponseWriter, r *http.Request) {
		if !preflight(w, r, limiter) {
			return
		}
		var input lookupRequest
		if err := decodeStrict(w, r, &input); err != nil || !isHexKey(input.Key) || !isHexKey(input.Pin) {
			writeError(w, http.StatusBadRequest)
			return
		}
		announcement, err := store.Lookup(input.Key, input.Pin, time.Now())
		if err != nil {
			writeStoreError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(announcement)
	})
	mux.HandleFunc("/v1/machines/register", func(w http.ResponseWriter, r *http.Request) {
		if !preflight(w, r, limiter) {
			return
		}
		var announcement directory.MachineAnnouncement
		if err := decodeStrict(w, r, &announcement); err != nil {
			writeError(w, http.StatusBadRequest)
			return
		}
		inviteToken := strings.TrimSpace(r.Header.Get(directory.InviteTokenHeader))
		if err := store.RegisterMachineWithInvite(announcement, inviteToken, time.Now()); err != nil {
			writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/v1/machines/rotate-invite", func(w http.ResponseWriter, r *http.Request) {
		if !preflight(w, r, limiter) {
			return
		}
		var req directory.RotateInviteRequest
		if err := decodeStrictLimit(w, r, &req, maxRotateInviteBytes); err != nil {
			writeError(w, http.StatusBadRequest)
			return
		}
		if err := store.RotateInvite(req, time.Now()); err != nil {
			writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/v1/machines/list", func(w http.ResponseWriter, r *http.Request) {
		if !preflight(w, r, limiter) {
			return
		}
		var input listMachinesRequest
		if err := decodeStrict(w, r, &input); err != nil || !isHexKey(input.TeamKey) {
			writeError(w, http.StatusBadRequest)
			return
		}
		machines, err := store.ListMachines(input.TeamKey, time.Now())
		if err != nil {
			writeStoreError(w, err)
			return
		}
		if machines == nil {
			machines = make([]directory.MachineAnnouncement, 0)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(listMachinesResponse{Machines: machines})
	})
	return http.TimeoutHandler(mux, requestTimeout, `{"Error":"request timeout"}`)
}

func preflight(w http.ResponseWriter, r *http.Request, limiter *sourceLimiter) bool {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeError(w, http.StatusBadRequest)
		return false
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed)
		return false
	}
	if !allowSource(limiter, remoteIP(r.RemoteAddr), time.Now()) {
		writeError(w, http.StatusTooManyRequests)
		return false
	}
	if !isJSON(r) {
		writeError(w, http.StatusUnsupportedMediaType)
		return false
	}
	return true
}

func decodeStrict(w http.ResponseWriter, r *http.Request, dst any) error {
	return decodeStrictLimit(w, r, dst, maxRequestBytes)
}

func decodeStrictLimit(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func isJSON(r *http.Request) bool {
	mediaType := strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0])
	return strings.EqualFold(mediaType, "application/json")
}

func isHexKey(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func remoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return "invalid"
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return "invalid"
	}
	return addr.Unmap().String()
}

func allowSource(limiter *sourceLimiter, source string, now time.Time) bool {
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	entry, exists := limiter.sources[source]
	if !exists {
		if len(limiter.sources) >= maxSources {
			for key, value := range limiter.sources {
				if now.Sub(value.start) >= time.Minute {
					delete(limiter.sources, key)
				}
			}
			if len(limiter.sources) >= maxSources {
				return false
			}
		}
		limiter.sources[source] = sourceLimit{start: now, count: 1}
		return true
	}
	if now.Sub(entry.start) >= time.Minute || now.Before(entry.start) {
		limiter.sources[source] = sourceLimit{start: now, count: 1}
		return true
	}
	if entry.count >= requestsPerMinute {
		return false
	}
	entry.count++
	limiter.sources[source] = entry
	return true
}

func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrMissing):
		writeError(w, http.StatusNotFound)
	case errors.Is(err, ErrForbidden):
		writeError(w, http.StatusForbidden)
	case errors.Is(err, ErrInvalid):
		writeError(w, http.StatusBadRequest)
	case errors.Is(err, ErrConflict):
		writeError(w, http.StatusConflict)
	case errors.Is(err, ErrFull):
		writeError(w, http.StatusTooManyRequests)
	default:
		writeError(w, http.StatusInternalServerError)
	}
}

func writeError(w http.ResponseWriter, status int) {
	http.Error(w, http.StatusText(status), status)
}
