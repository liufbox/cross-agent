package probe

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const snapshotVersion = 1

type persistentState struct {
	Version     int          `json:"version"`
	AdminHash   string       `json:"admin_sha256"`
	Bindings    []binding    `json:"bindings"`
	Adapters    []adapter    `json:"adapters"`
	Invitations []invitation `json:"invitations"`
	Messages    []message    `json:"messages"`
	Queue       []string     `json:"queue"`
}

func adminDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// OpenPersistent opens a versioned JSON snapshot. With create=true, statePath
// must not exist and a valid empty snapshot is written before the handler is returned.
func OpenPersistent(adminToken, statePath string, create bool) (http.Handler, error) {
	if adminToken == "" {
		return nil, errors.New("admin token must not be empty")
	}
	path, err := filepath.Abs(statePath)
	if err != nil {
		return nil, fmt.Errorf("resolve state path: %w", err)
	}
	if strings.TrimSpace(statePath) == "" {
		return nil, errors.New("state path must not be empty")
	}
	s := newServer(adminToken)
	s.statePath = path
	if create {
		if _, err := os.Lstat(path); err == nil {
			return nil, fmt.Errorf("state file already exists: %s", path)
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("inspect state file: %w", err)
		}
		reserve, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, fmt.Errorf("reserve new state path: %w", err)
		}
		if err := reserve.Close(); err != nil {
			_ = os.Remove(path)
			return nil, fmt.Errorf("close reserved state path: %w", err)
		}
		created := false
		defer func() {
			if !created {
				_ = os.Remove(path)
			}
		}()
		if err := s.writeSnapshotLocked(); err != nil {
			return nil, fmt.Errorf("create initial state snapshot: %w", err)
		}
		created = true
		return s, nil
	}
	if err := s.loadSnapshot(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *server) snapshotLocked() persistentState {
	state := persistentState{
		Version:     snapshotVersion,
		AdminHash:   adminDigest(s.admin),
		Bindings:    make([]binding, 0, len(s.bindings)),
		Adapters:    make([]adapter, 0, len(s.adapters)),
		Invitations: make([]invitation, 0, len(s.invitations)),
		Messages:    make([]message, 0, len(s.messages)),
		Queue:       make([]string, 0, len(s.queue)),
	}
	for _, v := range s.bindings {
		state.Bindings = append(state.Bindings, *v)
	}
	for _, v := range s.adapters {
		state.Adapters = append(state.Adapters, v)
	}
	for _, v := range s.invitations {
		if time.Now().Before(v.ExpiresAt) {
			state.Invitations = append(state.Invitations, *v)
		}
	}
	for _, v := range s.messages {
		state.Messages = append(state.Messages, *v)
	}
	for _, item := range s.queue {
		if item != nil && !item.Probe && item.Message != nil {
			state.Queue = append(state.Queue, item.Message.ID)
		}
	}
	sort.Slice(state.Bindings, func(i, j int) bool { return state.Bindings[i].ID < state.Bindings[j].ID })
	sort.Slice(state.Adapters, func(i, j int) bool { return state.Adapters[i].Token < state.Adapters[j].Token })
	sort.Slice(state.Invitations, func(i, j int) bool { return state.Invitations[i].Token < state.Invitations[j].Token })
	sort.Slice(state.Messages, func(i, j int) bool { return state.Messages[i].ID < state.Messages[j].ID })
	return state
}

func (s *server) commitLocked() error {
	if s.statePath == "" {
		return nil
	}
	if s.storageErr != nil {
		return s.storageErr
	}
	if err := s.writeSnapshotLocked(); err != nil {
		s.storageErr = err
		s.wake()
		return err
	}
	return nil
}

func (s *server) writeSnapshotLocked() error {
	data, err := json.Marshal(s.snapshotLocked())
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	dir := filepath.Dir(s.statePath)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(s.statePath)+"-*.tmp")
	if err != nil {
		return fmt.Errorf("create state temporary file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set state permissions: %w", err)
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write state temporary file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync state temporary file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close state temporary file: %w", err)
	}
	if err := os.Rename(tmpPath, s.statePath); err != nil {
		return fmt.Errorf("replace state snapshot: %w", err)
	}
	return nil
}

func (s *server) loadSnapshot() error {
	info, err := os.Lstat(s.statePath)
	if err != nil {
		return fmt.Errorf("inspect state snapshot: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("state snapshot must be a regular file")
	}
	data, err := os.ReadFile(s.statePath)
	if err != nil {
		return fmt.Errorf("open state snapshot: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var state persistentState
	if err := dec.Decode(&state); err != nil {
		return fmt.Errorf("decode state snapshot: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("state snapshot has trailing data")
	}
	if state.Version != snapshotVersion {
		return fmt.Errorf("unsupported state snapshot version %d", state.Version)
	}
	want := adminDigest(s.admin)
	if len(state.AdminHash) != len(want) || subtle.ConstantTimeCompare([]byte(state.AdminHash), []byte(want)) != 1 {
		return errors.New("state snapshot administrator does not match")
	}
	if err := s.restoreSnapshot(state); err != nil {
		return err
	}
	// A claimed, unacknowledged delivery has uncertain transport state after a
	// restart. Record UNKNOWN and keep it out of the queue so it is never resent.
	changed := len(s.invitations) != len(state.Invitations)
	for _, m := range s.messages {
		if m.ClaimedBy != "" && !m.Acked && m.Result != "UNKNOWN" {
			m.Result = "UNKNOWN"
			changed = true
		}
	}
	for _, invitation := range s.invitations {
		if !time.Now().Before(invitation.ExpiresAt) {
			delete(s.invitations, invitation.Token)
			changed = true
		}
	}
	if changed {
		if err := s.writeSnapshotLocked(); err != nil {
			return fmt.Errorf("persist recovered delivery state: %w", err)
		}
	}
	return nil
}

func (s *server) restoreSnapshot(state persistentState) error {
	if state.Bindings == nil || state.Adapters == nil || state.Invitations == nil || state.Messages == nil || state.Queue == nil {
		return errors.New("state snapshot is incomplete")
	}
	mainByProject := map[string]bool{}
	for i := range state.Bindings {
		v := state.Bindings[i]
		if !uuidRE.MatchString(v.ID) || !uuidRE.MatchString(v.Project) || !uuidRE.MatchString(v.NativeID) || !validPlatform(v.Platform) || v.Token == "" || (v.State != "PENDING" && v.State != "PROBED" && v.State != "MAIN") {
			return errors.New("state snapshot contains an invalid binding")
		}
		key := nativeKey(v.Platform, v.NativeID)
		if _, exists := s.bindings[v.ID]; exists {
			return errors.New("state snapshot contains duplicate binding IDs")
		}
		if _, exists := s.byNative[key]; exists {
			return errors.New("state snapshot contains duplicate native identities")
		}
		if v.State == "MAIN" {
			if mainByProject[v.Project] {
				return errors.New("state snapshot contains multiple project mains")
			}
			mainByProject[v.Project] = true
		}
		copy := v
		s.bindings[v.ID] = &copy
		s.byNative[key] = v.ID
	}
	for _, v := range state.Adapters {
		if v.Token == "" || !validPlatform(v.Platform) {
			return errors.New("state snapshot contains an invalid adapter")
		}
		if v.Platform == "claude" && v.Binding == "" {
			return errors.New("state snapshot contains an unbound Claude adapter")
		}
		if v.Binding != "" {
			b := s.bindings[v.Binding]
			if b == nil || b.Platform != v.Platform {
				return errors.New("state snapshot contains an adapter with an invalid binding")
			}
		}
		if _, exists := s.adapters[v.Token]; exists {
			return errors.New("state snapshot contains duplicate adapters")
		}
		s.adapters[v.Token] = v
	}
	now := time.Now()
	for _, v := range state.Invitations {
		if v.Token == "" || !uuidRE.MatchString(v.Project) || !validPlatform(v.Platform) || v.ExpiresAt.IsZero() {
			return errors.New("state snapshot contains an invalid invitation")
		}
		if !now.Before(v.ExpiresAt) {
			continue
		}
		if _, exists := s.invitations[v.Token]; exists {
			return errors.New("state snapshot contains duplicate invitations")
		}
		copy := v
		s.invitations[v.Token] = &copy
	}
	for i := range state.Messages {
		v := state.Messages[i]
		from, to := s.bindings[v.From], s.bindings[v.To]
		if !uuidRE.MatchString(v.ID) || !uuidRE.MatchString(v.Project) || from == nil || to == nil || from.Project != v.Project || to.Project != v.Project || v.Kind != "SEND" && v.Kind != "ASK" && v.Kind != "REPLY" && v.Kind != "REPORT" && v.Kind != "ACCEPT" || v.Result != "" && v.Result != "ATTEMPTED" && v.Result != "UNKNOWN" || strings.TrimSpace(v.Text) == "" && !(v.Acked && v.ClaimedBy == "") {
			return errors.New("state snapshot contains an invalid message")
		}
		if v.ClaimedBy != "" {
			a, ok := s.adapters[v.ClaimedBy]
			if !ok || a.Platform != to.Platform || a.Binding != "" && a.Binding != v.To {
				return errors.New("state snapshot contains an invalid message claim")
			}
		}
		if _, exists := s.messages[v.ID]; exists {
			return errors.New("state snapshot contains duplicate messages")
		}
		copy := v
		s.messages[v.ID] = &copy
	}
	for _, m := range s.messages {
		if m.Kind == "SEND" {
			if m.Ref != "" {
				return errors.New("state snapshot contains an invalid send reference")
			}
			continue
		}
		up := s.messages[m.Ref]
		if up == nil || up.Project != m.Project || up.From != m.To || up.To != m.From {
			return errors.New("state snapshot contains an invalid upstream reference")
		}
		if m.Kind == "ASK" && up.Kind != "SEND" || m.Kind == "REPLY" && up.Kind != "ASK" || m.Kind == "ACCEPT" && up.Kind != "REPORT" || m.Kind == "REPORT" && up.Kind != "REPLY" && up.Kind != "SEND" {
			return errors.New("state snapshot contains an invalid upstream message kind")
		}
	}
	queuedIDs := map[string]bool{}
	for _, id := range state.Queue {
		m := s.messages[id]
		if m == nil || m.Acked || m.ClaimedBy != "" || queuedIDs[id] {
			return errors.New("state snapshot contains an invalid queue order")
		}
		queuedIDs[id] = true
		s.queue = append(s.queue, &queued{Message: m})
	}
	for id, m := range s.messages {
		if !m.Acked && m.ClaimedBy == "" && !queuedIDs[id] {
			return errors.New("state snapshot omits an unclaimed message from the queue")
		}
	}
	return nil
}
