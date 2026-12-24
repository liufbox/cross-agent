package team

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDashboardOutgoingAndActiveLeaseQueries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dashboard-outgoing.db")
	store := healthTestStore(t, path)
	defer store.Close()
	healthAddProject(t, store, "p", "Project", "a")
	healthAddMember(t, store, "a", "p", "READY")
	healthAddMember(t, store, "b", "p", "READY")
	now := time.Now().Unix()
	healthAddMessage(t, store, "p", "incoming", "a", "b", "center", "CLAIMED", now-10, now+100, 0)
	healthAddMessage(t, store, "p", "outgoing", "b", "a", "center", "QUEUED", now-20, 0, 0)

	var incoming int
	err := store.db.QueryRow(`SELECT COALESCE((SELECT pending FROM (`+strings.ReplaceAll(dashboardMemberActiveSQL, "{{recent_ack_timeouts}}", "0")+`) WHERE target_id='b'),0)`, now-120, now, "p").Scan(&incoming)
	if err != nil {
		t.Fatal(err)
	}
	if incoming != 1 {
		t.Fatalf("derived incoming query=%d, want 1", incoming)
	}

	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	members, err := dashboardMembers(context.Background(), tx, "p", "member_exits", "m.role_updated_at", now-120, now, nil, nil, true, true, true, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 {
		t.Fatalf("members=%+v", members)
	}
	for _, member := range members {
		if member.Alias == "b" && (member.Pending != 1 || member.OutgoingUnsettled != 1 || member.TransferBlocked != 1) {
			t.Fatalf("full member query lost counts: %+v", member)
		}
	}
}
