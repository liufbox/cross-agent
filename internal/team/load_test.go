package team

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type loadMember struct {
	id       string
	project  string
	platform string
	native   string
	secret   string
	alias    string
}

func (m loadMember) request(op string) Request {
	return Request{Op: op, Platform: m.platform, Native: m.native, Secret: m.secret}
}

type loadSizes struct {
	db, wal, total int64
}

func TestStoreLoad(t *testing.T) {
	rawCount := os.Getenv("AGENTLINK_LOAD_MESSAGES")
	if rawCount == "" {
		t.Skip("set AGENTLINK_LOAD_MESSAGES to run the SQLite load test")
	}
	loadCount, err := strconv.Atoi(rawCount)
	if err != nil || loadCount < 1 {
		t.Fatalf("AGENTLINK_LOAD_MESSAGES must be a positive integer, got %q", rawCount)
	}

	dbPath := filepath.Join(t.TempDir(), "load.sqlite")

	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if store != nil {
			_ = store.Close()
		}
	}()
	project, members := makeLoadRoster(t, store)
	if queued, err := store.QueuedCodex(); err != nil || len(queued) != 0 {
		t.Fatalf("QueuedCodex before any mail = %v, %v; want empty", queued, err)
	}
	body := strings.Repeat("x", 2048)
	var max loadSizes
	updateMaxSizes(t, dbPath, &max)

	// Keep 6,000 center messages queued across a real close/open boundary.
	backlogIDs := make(map[string]time.Time, 6000)
	for i := 0; i < 6000; i++ {
		senderIndex := i % len(members)
		sender := members[senderIndex]
		target := members[(senderIndex+1)%len(members)]
		id := fmt.Sprintf("%d-backlog-%06d", time.Now().Unix(), i)
		started := time.Now()
		response, err := store.Do(loadSendRequest(sender, target, id, body))
		if err != nil {
			t.Fatalf("enqueue backlog %d: %v", i, err)
		}
		backlogIDs[response.ID] = started
		if i%250 == 249 {
			updateMaxSizes(t, dbPath, &max)
		}
	}
	if queued, err := store.QueuedCodex(); err != nil || len(queued) == 0 {
		t.Fatalf("QueuedCodex before restart = %v, %v; want queued codex targets", queued, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = nil
	store, err = Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if queued, err := store.QueuedCodex(); err != nil || len(queued) == 0 {
		t.Fatalf("QueuedCodex after restart = %v, %v; queued deliveries were lost", queued, err)
	}
	backlogLatencies, processed, err := drainLoadMessages(store, members, body, backlogIDs)
	if err != nil {
		t.Fatalf("drain 6,000-message backlog: %v", err)
	}
	if processed != 6000 {
		t.Fatalf("processed backlog = %d, want 6000", processed)
	}
	if queued, err := store.QueuedCodex(); err != nil || len(queued) != 0 {
		t.Fatalf("QueuedCodex after backlog drain = %v, %v; want empty", queued, err)
	}

	// Send with all 20 members concurrently, then receive concurrently by target.
	const batchSize = 100
	loadStarted := time.Now()
	latencies := make([]time.Duration, 0, loadCount)
	var loadProcessed int
	for base := 0; base < loadCount; base += batchSize {
		n := min(batchSize, loadCount-base)
		batchStarts := make(map[string]time.Time, n)
		var startsMu sync.Mutex
		errCh := make(chan error, n)
		var senders sync.WaitGroup
		for memberIndex := range members {
			senders.Add(1)
			go func(memberIndex int) {
				defer senders.Done()
				from := members[memberIndex]
				for i := memberIndex; i < n; i += len(members) {
					to := members[(memberIndex+1)%len(members)]
					id := fmt.Sprintf("%d-load-%09d", time.Now().Unix(), base+i)
					started := time.Now()
					r := loadSendRequest(from, to, id, body)
					response, err := store.Do(r)
					if err != nil {
						errCh <- fmt.Errorf("send %d: %w", base+i, err)
						return
					}
					replayed, err := store.Do(r)
					if err != nil || replayed.ID != response.ID || replayed.State != "REPLAY" {
						errCh <- fmt.Errorf("idempotency replay %d: response=%#v error=%v", base+i, replayed, err)
						return
					}
					startsMu.Lock()
					batchStarts[response.ID] = started
					startsMu.Unlock()
				}
			}(memberIndex)
		}
		senders.Wait()
		close(errCh)
		for err := range errCh {
			if err != nil {
				t.Fatal(err)
			}
		}
		batchLatencies, count, err := drainLoadMessages(store, members, body, batchStarts)
		if err != nil {
			t.Fatalf("drain live load batch at %d: %v", base, err)
		}
		if count != n {
			t.Fatalf("batch at %d processed %d messages, want %d", base, count, n)
		}
		loadProcessed += count
		latencies = append(latencies, batchLatencies...)
		updateMaxSizes(t, dbPath, &max)
	}
	loadDuration := time.Since(loadStarted)
	if loadProcessed != loadCount {
		t.Fatalf("processed load = %d, want %d", loadProcessed, loadCount)
	}
	if queued, err := store.QueuedCodex(); err != nil || len(queued) != 0 {
		t.Fatalf("QueuedCodex after load = %v, %v; want empty", queued, err)
	}
	assertLoadResults(t, store, project, members[0], 6000+loadCount)
	updateMaxSizes(t, dbPath, &max)
	if len(latencies) == 0 {
		t.Fatal("no completion latencies were recorded")
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p95 := latencies[(95*len(latencies)+99)/100-1]
	sort.Slice(backlogLatencies, func(i, j int) bool { return backlogLatencies[i] < backlogLatencies[j] })
	backlogP95 := backlogLatencies[(95*len(backlogLatencies)+99)/100-1]
	fmt.Printf("LOAD live=%d backlog=6000 live_complete_s=%.2f live_messages_per_s=%.2f p95_ms=%.2f max_db=%d max_wal=%d max_total=%d failures=0\n",
		loadProcessed, loadDuration.Seconds(), float64(loadProcessed)/loadDuration.Seconds(), float64(p95.Microseconds())/1000,
		max.db, max.wal, max.total)
	t.Logf("messages=%d live=%d elapsed=%s live_messages_per_second=%.2f live_p95=%s backlog_p95=%s max_db=%d max_wal=%d max_total=%d failures=0",
		loadProcessed+6000, loadProcessed, loadDuration, float64(loadProcessed)/loadDuration.Seconds(), p95, backlogP95, max.db, max.wal, max.total)
}

func makeLoadRoster(t *testing.T, s *Store) (string, []loadMember) {
	t.Helper()
	members := make([]loadMember, 20)
	for i := range members {
		platform := "claude"
		native := "claude-" + uid()
		peer := fmt.Sprintf("claude-native-%02d", i)
		if i%2 == 0 {
			platform = "codex"
			native = uid()
			peer = "ignored-by-codex"
		}
		members[i] = loadMember{platform: platform, native: native, secret: uid(), alias: fmt.Sprintf("load-agent-%02d", i)}
		var joined Response
		var err error
		if i == 0 {
			joined, err = s.Do(Request{Op: "create", Project: "SQLite load", Platform: platform, Native: native, Secret: members[i].secret, Alias: "master", Role: "load coordinator", Peer: peer})
		} else {
			joined, err = s.Do(Request{Op: "join", Project: membersProject(t, s), Platform: platform, Native: native, Secret: members[i].secret, Alias: members[i].alias, Role: "load participant", Peer: peer})
		}
		if err != nil {
			t.Fatalf("register load member %d: %v", i, err)
		}
		if joined.Challenge == "" {
			t.Fatalf("load member %d did not receive a challenge", i)
		}
		project := joined.Project
		verified, err := s.Do(Request{Op: "verify", Project: project, Platform: platform, Native: native, Secret: members[i].secret, Challenge: joined.Challenge})
		if err != nil || verified.Self.State != "READY" {
			t.Fatalf("verify load member %d: state=%s error=%v", i, verified.Self.State, err)
		}
		members[i].id = joined.Self.ID
		members[i].project = project
		if i == 0 {
			members[i].alias = joined.Self.Alias
		}
	}
	return membersProject(t, s), members
}

func membersProject(t *testing.T, s *Store) string {
	t.Helper()
	var project string
	if err := s.db.QueryRow(`SELECT id FROM projects WHERE name='SQLite load'`).Scan(&project); err != nil {
		t.Fatalf("get load project: %v", err)
	}
	return project
}

func loadSendRequest(from, to loadMember, id, body string) Request {
	r := from.request("send")
	r.Target = "@" + to.alias
	r.ID = id
	r.Route = "center"
	r.Text = body
	return r
}

func drainLoadMessages(s *Store, members []loadMember, body string, starts map[string]time.Time) ([]time.Duration, int, error) {
	errCh := make(chan error, len(members))
	var wg sync.WaitGroup
	var mu sync.Mutex
	completed := make([]time.Duration, 0, len(starts))
	count := 0
	for _, member := range members {
		member := member
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				response, err := s.Do(member.request("next"))
				if err != nil {
					errCh <- err
					return
				}
				if len(response.Messages) == 0 {
					return
				}
				message := response.Messages[0]
				if message.Text != body {
					errCh <- fmt.Errorf("message %s body length=%d, want %d", message.ID, len(message.Text), len(body))
					return
				}
				if _, ok := starts[message.ID]; !ok {
					errCh <- fmt.Errorf("received untracked or duplicate message %s", message.ID)
					return
				}
				result := member.request("result")
				result.ID, result.State = message.ID, "ATTEMPTED"
				if _, err := s.Do(result); err != nil {
					errCh <- fmt.Errorf("result %s: %w", message.ID, err)
					return
				}
				ack := member.request("ack")
				ack.ID = message.ID
				if _, err := s.Do(ack); err != nil {
					errCh <- fmt.Errorf("ack %s: %w", message.ID, err)
					return
				}
				consume := member.request("consume")
				consume.ID = message.ID
				if _, err := s.Do(consume); err != nil {
					errCh <- fmt.Errorf("consume %s: %w", message.ID, err)
					return
				}
				if _, err := s.Do(consume); err != nil {
					errCh <- fmt.Errorf("repeat consume %s: %w", message.ID, err)
					return
				}
				mu.Lock()
				completed = append(completed, time.Since(starts[message.ID]))
				count++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			return nil, count, err
		}
	}
	if count != len(starts) {
		return nil, count, fmt.Errorf("processed %d messages, want %d", count, len(starts))
	}
	return completed, count, nil
}

func assertLoadResults(t *testing.T, s *Store, project string, admin loadMember, want int) {
	t.Helper()
	status := admin.request("status")
	status.Project = project
	response, err := s.Do(status)
	if err != nil {
		t.Fatalf("load stats: %v", err)
	}
	if response.Counts["sent"] != int64(want) || response.Counts["consumed"] != int64(want) || response.Counts["center"] != int64(want) || response.Counts["pending"] != 0 {
		t.Fatalf("unexpected message counts: %#v; want sent=consumed=center=%d and pending=0", response.Counts, want)
	}
	var total, consumed, withBody, distinct int
	if err := s.db.QueryRow(`SELECT COUNT(*),COUNT(DISTINCT request_id) FROM mail_messages WHERE project=?`, project).Scan(&total, &distinct); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND consumed_at>0`, project).Scan(&consumed); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND text<>''`, project).Scan(&withBody); err != nil {
		t.Fatal(err)
	}
	if total != want || consumed != want || distinct != want || withBody != 0 {
		t.Fatalf("persisted rows total=%d consumed=%d distinct=%d with_body=%d; want total=consumed=distinct=%d and no bodies", total, consumed, distinct, withBody, want)
	}
}

func updateMaxSizes(t *testing.T, dbPath string, max *loadSizes) {
	t.Helper()
	statSize := func(path string) int64 {
		stat, err := os.Stat(path)
		if os.IsNotExist(err) {
			return 0
		}
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		return stat.Size()
	}
	dbSize := statSize(dbPath)
	walSize := statSize(dbPath + "-wal")
	if dbSize > max.db {
		max.db = dbSize
	}
	if walSize > max.wal {
		max.wal = walSize
	}
	if total := dbSize + walSize; total > max.total {
		max.total = total
	}
}
