package team

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newGroupTestMember(t *testing.T, s *Store, project, platform, native, secret, alias, groupID string) Member {
	t.Helper()
	resp, err := s.Do(Request{
		Op: "join", Project: project, Platform: platform, Native: native, Secret: secret, Alias: alias, GroupID: groupID,
	})
	if err != nil {
		t.Fatalf("join %s failed: %v", alias, err)
	}
	if _, err := s.Do(Request{
		Op: "verify", Platform: platform, Native: native, Secret: secret, Challenge: resp.Challenge,
	}); err != nil {
		t.Fatalf("verify %s failed: %v", alias, err)
	}
	who, err := s.Do(Request{Op: "whoami", Platform: platform, Native: native, Secret: secret})
	if err != nil {
		t.Fatalf("whoami %s failed: %v", alias, err)
	}
	return who.Self
}

func TestGroupsLegacyMigrationAndIDRules(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT NOT NULL, main_id TEXT NOT NULL DEFAULT '', version INTEGER NOT NULL DEFAULT 1);
		CREATE TABLE members (id TEXT PRIMARY KEY, project TEXT NOT NULL, platform TEXT NOT NULL, native TEXT NOT NULL, alias TEXT NOT NULL, role TEXT NOT NULL DEFAULT '', peer TEXT NOT NULL DEFAULT '', secret TEXT NOT NULL, state TEXT NOT NULL);
		INSERT INTO projects(id,name,main_id,version) VALUES('11111111-1111-4111-8111-111111111111','Legacy','m1',1);
		INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('m1','11111111-1111-4111-8111-111111111111','codex','22222222-2222-4222-8222-222222222222','creator','','','s','READY');
	`)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()

	// Open creates core tables; simulate a pre-R6.8 DB by dropping R6.8 columns/table before reading dashboard.
	s0, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy seed failed: %v", err)
	}
	if _, err := s0.db.Exec(`
		DROP TABLE IF EXISTS groups;
		ALTER TABLE projects DROP COLUMN tier_mode;
		ALTER TABLE projects DROP COLUMN cross_group_policy;
		ALTER TABLE members DROP COLUMN group_id;
	`); err != nil {
		_ = s0.Close()
		t.Fatal(err)
	}
	_ = s0.Close()

	// ReadDashboardWithNames must degrade gracefully on legacy DB BEFORE Open() migrates it.
	legacyProj, err := ReadDashboardWithNames(context.Background(), dbPath, nil)
	if err != nil {
		t.Fatalf("legacy ReadDashboardWithNames failed: %v", err)
	}
	if len(legacyProj) != 1 || legacyProj[0].TierMode != "flat" || legacyProj[0].CrossGroupPolicy != "via_lead" || len(legacyProj[0].Groups) != 0 {
		t.Fatalf("unexpected legacy dashboard projection: %+v", legacyProj)
	}

	// Open migrates idempotently to flat defaults.
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy db failed: %v", err)
	}
	defer s.Close()

	var tierMode, crossPolicy string
	if err := s.db.QueryRow(`SELECT tier_mode,cross_group_policy FROM projects WHERE id='11111111-1111-4111-8111-111111111111'`).Scan(&tierMode, &crossPolicy); err != nil {
		t.Fatal(err)
	}
	if tierMode != "flat" || crossPolicy != "via_lead" {
		t.Fatalf("migrated defaults got (%q,%q), want (flat,via_lead)", tierMode, crossPolicy)
	}

	// Reserved and invalid group_id rejected; auto-slug reserved word falls back to g1.
	for _, bad := range []string{"master", "all", "none", "unassigned", "direct", "Bad!", "a b"} {
		if _, err := s.AdminGroupCreate(Request{Project: "11111111-1111-4111-8111-111111111111", GroupID: bad, GroupName: "测试"}); GroupErrorCode(err) != "group_invalid_field" {
			t.Errorf("group_id=%q expected group_invalid_field, got %v", bad, err)
		}
	}
	resReservedSlug, err := s.AdminGroupCreate(Request{Project: "11111111-1111-4111-8111-111111111111", GroupName: "master"})
	if err != nil {
		t.Fatalf("auto-slug reserved name create failed: %v", err)
	}
	if resReservedSlug.Group.GroupID != "g1" {
		t.Fatalf("expected reserved slug fallback g1, got %q", resReservedSlug.Group.GroupID)
	}
	resZH, err := s.AdminGroupCreate(Request{Project: "11111111-1111-4111-8111-111111111111", GroupName: "购买模块"})
	if err != nil {
		t.Fatalf("chinese auto-id create failed: %v", err)
	}
	if resZH.Group.GroupID != "g2" {
		t.Fatalf("expected g2, got %q", resZH.Group.GroupID)
	}
	// Multi-project isolation: same group_id allowed in another project.
	p2, err := s.Do(Request{Op: "create", Project: "Proj2", Platform: "codex", Native: "33333333-3333-4333-8333-333333333333", Secret: "sec-p2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminGroupCreate(Request{Project: p2.Project, GroupID: "g1", GroupName: "另一个G1"}); err != nil {
		t.Fatalf("cross-project same group_id should succeed: %v", err)
	}
}

func TestGroupsCreateMergeDisbandDeleteAndSetMain(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	masterNative := "10000000-0000-4000-8000-000000000001"
	masterCreate, err := s.Do(Request{Op: "create", Project: "Shop", Platform: "codex", Native: masterNative, Secret: "sec-m", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "codex", Native: masterNative, Secret: "sec-m", Challenge: masterCreate.Challenge}); err != nil {
		t.Fatal(err)
	}
	proj := masterCreate.Project

	mLead := newGroupTestMember(t, s, proj, "claude", "10000000-0000-4000-8000-000000000002", "sec-l", "lead1", "")
	mDev := newGroupTestMember(t, s, proj, "codex", "10000000-0000-4000-8000-000000000003", "sec-d", "dev1", "")
	mOther := newGroupTestMember(t, s, proj, "claude", "10000000-0000-4000-8000-000000000004", "sec-o", "dev2", "")

	// team create --group must fail.
	if _, err := s.Do(Request{Op: "create", Project: "Bad", Platform: "codex", Native: "10000000-0000-4000-8000-000000000099", Secret: "sec-x", GroupID: "g1"}); GroupErrorCode(err) != "group_invalid_field" {
		t.Fatalf("expected group_invalid_field for create --group, got %v", err)
	}

	// Atomic create with --members + --lead (lead omitted from --members auto-included).
	created, err := s.Do(Request{
		Op: "group-create", Platform: "codex", Native: masterNative, Secret: "sec-m",
		GroupName: "购买模块", GroupKind: "模块", GroupScope: "下单与支付",
		Target: "@lead1", MemberAliases: "@dev1, @dev1",
	})
	if err != nil {
		t.Fatalf("group-create failed: %v", err)
	}
	gid := created.Group.GroupID
	if created.Group.LeadAlias != "lead1" || created.Group.MemberCount != 2 {
		t.Fatalf("unexpected created group: %+v", created.Group)
	}

	// Rollback when any member is @master.
	if _, err := s.Do(Request{
		Op: "group-create", Platform: "codex", Native: masterNative, Secret: "sec-m",
		GroupID: "badgrp", GroupName: "坏组", MemberAliases: "dev2,pm",
	}); GroupErrorCode(err) != "group_invalid_field" {
		t.Fatalf("expected rollback on @master member, got %v", err)
	}
	if _, err := s.db.Exec(`SELECT 1 FROM groups WHERE project=? AND group_id='badgrp'`, proj); err != nil {
		t.Fatal(err)
	}
	var badExists bool
	_ = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM groups WHERE project=? AND group_id='badgrp')`, proj).Scan(&badExists)
	if badExists {
		t.Fatal("badgrp should have rolled back")
	}

	// Delete non-empty group must fail with group_not_empty.
	if _, err := s.Do(Request{Op: "group-delete", Platform: "codex", Native: masterNative, Secret: "sec-m", GroupID: gid}); GroupErrorCode(err) != "group_not_empty" {
		t.Fatalf("expected group_not_empty, got %v", err)
	}

	// Rejoin existing member with different --group MUST reject with group_reassign_rejected BEFORE existence check.
	if _, err := s.Do(Request{Op: "join", Project: proj, Platform: "codex", Native: "10000000-0000-4000-8000-000000000003", Secret: "sec-d", GroupID: "disbanded-nonexistent"}); GroupErrorCode(err) != "group_reassign_rejected" {
		t.Fatalf("expected group_reassign_rejected before group_not_found, got %v", err)
	}

	// ForceVacateLead with wrong expected_lead_group_id fails with stale_version.
	if _, err := s.AdminGroupAssignMember(Request{Project: proj, GroupID: "none", Target: "@lead1"}); GroupErrorCode(err) != "group_lead_conflict" {
		t.Fatalf("expected group_lead_conflict without force_vacate_lead, got %v", err)
	}
	if _, err := s.AdminGroupAssignMember(Request{Project: proj, GroupID: "none", Target: "@lead1", ForceVacateLead: true, ExpectedLeadGroupID: "wrong-gid"}); GroupErrorCode(err) != "stale_version" {
		t.Fatalf("expected stale_version on mismatched expected_lead_group_id, got %v", err)
	}

	// Atomic replace lead: old lead stays in group as normal member.
	if _, err := s.AdminGroupSetLead(Request{Project: proj, GroupID: gid, Target: "@dev2"}); err != nil {
		t.Fatalf("atomic replace lead failed: %v", err)
	}
	var lead1GID, dev2GID string
	_ = s.db.QueryRow(`SELECT group_id FROM members WHERE id=?`, mLead.ID).Scan(&lead1GID)
	_ = s.db.QueryRow(`SELECT group_id FROM members WHERE id=?`, mOther.ID).Scan(&dev2GID)
	if lead1GID != gid || dev2GID != gid {
		t.Fatalf("after atomic replace lead: lead1=%q dev2=%q want %q", lead1GID, dev2GID, gid)
	}

	// SetMain on a grouped lead clears group_id AND emits GROUP_LEAD_VACATED.
	ver, _ := s.version(proj)
	if _, err := s.SetMain(proj, "@dev2", ver); err != nil {
		t.Fatalf("SetMain on group lead failed: %v", err)
	}
	_ = s.db.QueryRow(`SELECT group_id FROM members WHERE id=?`, mOther.ID).Scan(&dev2GID)
	if dev2GID != "" {
		t.Fatalf("promoted main group_id=%q want empty", dev2GID)
	}
	var vacatedEvents int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM member_events WHERE project=? AND kind='GROUP_LEAD_VACATED'`, proj).Scan(&vacatedEvents)
	if vacatedEvents != 1 {
		t.Fatalf("expected 1 GROUP_LEAD_VACATED, got %d", vacatedEvents)
	}
	// SetMain on a NON-lead grouped member ALSO clears group_id.
	ver, _ = s.version(proj)
	if _, err := s.SetMain(proj, "@dev1", ver); err != nil {
		t.Fatalf("SetMain on non-lead grouped member failed: %v", err)
	}
	var dev1GID string
	_ = s.db.QueryRow(`SELECT group_id FROM members WHERE id=?`, mDev.ID).Scan(&dev1GID)
	if dev1GID != "" {
		t.Fatalf("promoted non-lead member group_id=%q want empty", dev1GID)
	}

	// Switch back to @pm and enable two_tier; send a queued message to @group:<gid> then disband.
	ver, _ = s.version(proj)
	if _, err := s.SetMain(proj, "@pm", ver); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminGroupSetLead(Request{Project: proj, GroupID: gid, Target: "@lead1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminProjectTier(Request{Project: proj, TierMode: "two_tier", CrossGroupPolicy: "via_lead"}); err != nil {
		t.Fatal(err)
	}
	// Send message from codex @pm to @group:<gid> (claude @lead1).
	reqID := "1700000000-" + uid()
	now := time.Now().Unix()
	reqID = formatReqID(now)
	res, err := s.Do(Request{Op: "resolve", Platform: "codex", Native: masterNative, Secret: "sec-m", Target: "@GROUP:" + strings.ToUpper(gid), ID: reqID, Digest: sha256Hex("hello")})
	if err != nil {
		t.Fatalf("resolve @group failed: %v", err)
	}
	if res.Target != mLead.ID {
		t.Fatalf("resolve @group target=%q want %q", res.Target, mLead.ID)
	}
	sent, err := s.Do(Request{Op: "send", Platform: "codex", Native: masterNative, Secret: "sec-m", Target: "@GROUP:" + strings.ToUpper(gid), Query: res.Target, Route: res.Route, ID: reqID, MsgType: "update", Text: "hello"})
	if err != nil {
		t.Fatalf("send @group failed: %v", err)
	}
	// Disband non-empty group: members revert to ungrouped, group deleted, message preserved.
	if _, err := s.AdminGroupDisband(proj, gid); err != nil {
		t.Fatalf("disband failed: %v", err)
	}
	_ = s.db.QueryRow(`SELECT group_id FROM members WHERE id=?`, mLead.ID).Scan(&lead1GID)
	if lead1GID != "" {
		t.Fatalf("after disband lead1 group_id=%q want empty", lead1GID)
	}
	var msgTargetAddr string
	_ = s.db.QueryRow(`SELECT target_address FROM mail_messages WHERE id=?`, sent.ID).Scan(&msgTargetAddr)
	if msgTargetAddr != "@group:"+gid {
		t.Fatalf("preserved message target_address=%q want @group:%s", msgTargetAddr, gid)
	}
	// New resolve to disbanded @group:<gid> returns group_not_found.
	if _, err := s.Do(Request{Op: "resolve", Platform: "codex", Native: masterNative, Secret: "sec-m", Target: "@group:" + gid}); GroupErrorCode(err) != "group_not_found" {
		t.Fatalf("expected group_not_found after disband, got %v", err)
	}
	// Former member can now contact @master directly again under two_tier.
	if _, err := s.Do(Request{Op: "resolve", Platform: "claude", Native: "10000000-0000-4000-8000-000000000002", Secret: "sec-l", Target: "@master"}); err != nil {
		t.Fatalf("disbanded member should reach @master directly: %v", err)
	}
}

func TestTwoTierRoutingMatrixAndNoNativeLeak(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "tier.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	mNative := "20000000-0000-4000-8000-000000000001"
	mc, err := s.Do(Request{Op: "create", Project: "TierProj", Platform: "codex", Native: mNative, Secret: "s-m", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "codex", Native: mNative, Secret: "s-m", Challenge: mc.Challenge}); err != nil {
		t.Fatal(err)
	}
	proj := mc.Project

	aLead := newGroupTestMember(t, s, proj, "claude", "20000000-0000-4000-8000-000000000002", "s-al", "alead", "")
	aMem := newGroupTestMember(t, s, proj, "codex", "20000000-0000-4000-8000-000000000003", "s-am", "amem", "")
	bLead := newGroupTestMember(t, s, proj, "claude", "20000000-0000-4000-8000-000000000004", "s-bl", "blead", "")
	bMem := newGroupTestMember(t, s, proj, "claude", "20000000-0000-4000-8000-000000000005", "s-bm", "bmem", "")
	direct := newGroupTestMember(t, s, proj, "claude", "20000000-0000-4000-8000-000000000006", "s-dir", "assistant", "")

	gA, err := s.AdminGroupCreate(Request{Project: proj, GroupID: "buy", GroupName: "购买模块", Target: "@alead", MemberAliases: "amem"})
	if err != nil {
		t.Fatal(err)
	}
	gB, err := s.AdminGroupCreate(Request{Project: proj, GroupID: "qa", GroupName: "验收模块", Target: "@blead", MemberAliases: "bmem"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminProjectTier(Request{Project: proj, TierMode: "two_tier", CrossGroupPolicy: "via_lead"}); err != nil {
		t.Fatal(err)
	}

	// 1. Grouped same-platform member -> @master MUST return tier_route_blocked (NO native leak!).
	_, err = s.Do(Request{Op: "resolve", Platform: "codex", Native: "20000000-0000-4000-8000-000000000003", Secret: "s-am", Target: "@master"})
	var blocked *TierRouteBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("expected TierRouteBlockedError for member->@master, got %v", err)
	}
	if !strings.Contains(err.Error(), "购买模块(@group:buy)") {
		t.Fatalf("error should include Chinese group name: %s", err.Error())
	}
	if strings.Contains(err.Error(), mNative) || strings.Contains(err.Error(), "threadId=") {
		t.Fatalf("tier_route_blocked leaked native ID: %s", err.Error())
	}

	// 2. @master -> grouped member blocked by default; allowed with BypassTier.
	if _, err := s.Do(Request{Op: "resolve", Platform: "codex", Native: mNative, Secret: "s-m", Target: "@amem"}); !errors.As(err, &blocked) {
		t.Fatalf("expected master->member blocked without bypass, got %v", err)
	}
	if _, err := s.Do(Request{Op: "resolve", Platform: "codex", Native: mNative, Secret: "s-m", Target: "@amem", BypassTier: true}); !errors.As(err, new(*SamePlatformNativeError)) {
		t.Fatalf("expected bypass to pass tier gate and hit SamePlatformNativeError, got %v", err)
	}

	// 3. @master -> grouped member (cross-platform) with BypassTier succeeds; reply with --ref succeeds.
	rid := formatReqID(time.Now().Unix())
	rsv, err := s.Do(Request{Op: "resolve", Platform: "codex", Native: mNative, Secret: "s-m", Target: "@bmem", BypassTier: true})
	if err != nil {
		t.Fatalf("master bypass resolve @bmem failed: %v", err)
	}
	sent, err := s.Do(Request{Op: "send", Platform: "codex", Native: mNative, Secret: "s-m", Target: "@bmem", Query: rsv.Target, Route: rsv.Route, ID: rid, MsgType: "task", Text: "check", BypassTier: true})
	if err != nil {
		t.Fatalf("master bypass send @bmem failed: %v", err)
	}
	if _, err := s.Do(Request{Op: "resolve", Platform: "claude", Native: "20000000-0000-4000-8000-000000000005", Secret: "s-bm", Target: "@master", Ref: sent.ID}); err != nil {
		t.Fatalf("grouped member --ref reply to @master should escape two_tier: %v", err)
	}

	// 4. Direct (ungrouped claude) -> @group:buy (lead is claude) passes two_tier and hits SamePlatformNativeError; direct -> @amem blocked by two_tier.
	if _, err := s.Do(Request{Op: "resolve", Platform: "claude", Native: "20000000-0000-4000-8000-000000000006", Secret: "s-dir", Target: "@group:" + gA.Group.GroupID}); !errors.As(err, new(*SamePlatformNativeError)) {
		t.Fatalf("ungrouped -> @group should pass two_tier (expect SamePlatformNativeError), got: %v", err)
	}
	if _, err := s.Do(Request{Op: "resolve", Platform: "claude", Native: "20000000-0000-4000-8000-000000000006", Secret: "s-dir", Target: "@amem"}); !errors.As(err, &blocked) {
		t.Fatalf("ungrouped -> grouped member should be blocked under via_lead, got %v", err)
	}

	// 5. Cross-group member -> member blocked under via_lead; allowed when target group lead is vacant.
	if _, err := s.Do(Request{Op: "resolve", Platform: "codex", Native: "20000000-0000-4000-8000-000000000003", Secret: "s-am", Target: "@bmem"}); !errors.As(err, &blocked) {
		t.Fatalf("cross-group member->member should be blocked, got %v", err)
	}
	// Put lead B into HANDOFF -> @group:qa returns group_lead_unavailable AND escape hatch opens!
	ver, _ := s.version(proj)
	if _, err := s.Do(Request{Op: "leave", State: "begin", Project: proj, ID: bLead.ID, Limit: int(ver), Platform: "claude", Native: "20000000-0000-4000-8000-000000000004", Secret: "s-bl"}); err != nil {
		t.Fatalf("lead B handoff failed: %v", err)
	}
	if _, err := s.Do(Request{Op: "resolve", Platform: "codex", Native: mNative, Secret: "s-m", Target: "@group:" + gB.Group.GroupID}); GroupErrorCode(err) != "group_lead_unavailable" {
		t.Fatalf("expected group_lead_unavailable for HANDOFF lead, got %v", err)
	}
	if _, err := s.Do(Request{Op: "resolve", Platform: "codex", Native: "20000000-0000-4000-8000-000000000003", Secret: "s-am", Target: "@bmem"}); err != nil {
		t.Fatalf("escape hatch when target group lead is unavailable should allow cross-group resolve: %v", err)
	}
	// Also test sender-group vacant escape hatch: amem -> @bmem when buy lead is cleared (and qa lead restored).
	ver, _ = s.version(proj)
	if _, err := s.Do(Request{Op: "leave", State: "cancel", Project: proj, ID: bLead.ID, Limit: int(ver), Platform: "claude", Native: "20000000-0000-4000-8000-000000000004", Secret: "s-bl"}); err != nil {
		t.Fatalf("lead B cancel handoff failed: %v", err)
	}
	if _, err := s.AdminGroupSetLead(Request{Project: proj, GroupID: gA.Group.GroupID, Clear: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "resolve", Platform: "codex", Native: "20000000-0000-4000-8000-000000000003", Secret: "s-am", Target: "@bmem"}); err != nil {
		t.Fatalf("escape hatch when sender group lead is vacant should allow cross-group resolve: %v", err)
	}
	// Restore lead A and put lead B back into HANDOFF for master_hint check.
	if _, err := s.AdminGroupSetLead(Request{Project: proj, GroupID: gA.Group.GroupID, Target: "@alead"}); err != nil {
		t.Fatal(err)
	}
	ver, _ = s.version(proj)
	if _, err := s.Do(Request{Op: "leave", State: "begin", Project: proj, ID: bLead.ID, Limit: int(ver), Platform: "claude", Native: "20000000-0000-4000-8000-000000000004", Secret: "s-bl"}); err != nil {
		t.Fatalf("lead B handoff failed: %v", err)
	}

	// 6. master_hint summary & lead_hint populated on active calls.
	mWho, err := s.Do(Request{Op: "whoami", Platform: "codex", Native: mNative, Secret: "s-m"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mWho.MasterGroupSummary, "购买模块(@group:buy)") || !strings.Contains(mWho.MasterGroupSummary, "验收模块(@group:qa) 组长空缺!") {
		t.Fatalf("unexpected MasterGroupSummary: %q", mWho.MasterGroupSummary)
	}
	lWho, err := s.Do(Request{Op: "whoami", Platform: "claude", Native: "20000000-0000-4000-8000-000000000002", Secret: "s-al"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lWho.LeadHint, "购买模块") || !strings.Contains(lWho.LeadHint, "@group:buy") {
		t.Fatalf("unexpected LeadHint: %q", lWho.LeadHint)
	}
	_ = aLead
	_ = aMem
	_ = bMem
	_ = direct

	// 7. Lead -> ungrouped direct member (meIsLead && toGroup == "") MUST be allowed under two_tier.
	if _, err := s.Do(Request{Op: "resolve", Platform: "claude", Native: "20000000-0000-4000-8000-000000000002", Secret: "s-al", Target: "@assistant"}); !errors.As(err, new(*SamePlatformNativeError)) {
		t.Fatalf("group lead -> ungrouped should pass two_tier (expect SamePlatformNativeError), got: %v", err)
	}

	// 8. Direct mailSend (bypassing mailResolve) MUST also block tier_route_blocked BEFORE samePlatformNativeError (no native leak).
	directSendID := formatReqID(time.Now().Unix())
	_, err = s.Do(Request{Op: "send", Platform: "codex", Native: "20000000-0000-4000-8000-000000000003", Secret: "s-am", Target: "@master", Route: "center", ID: directSendID, MsgType: "update", Text: "should block"})
	if !errors.As(err, &blocked) {
		t.Fatalf("direct mailSend member->@master should return TierRouteBlockedError, got: %v", err)
	}
	if strings.Contains(err.Error(), mNative) || strings.Contains(err.Error(), "threadId=") {
		t.Fatalf("direct mailSend leaked native ID: %s", err.Error())
	}
}

func TestGroupsDeletePendingHandoffAssignStatesTakeoverPreservationAndDashboard(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "matrix.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	mNative := "50000000-0000-4000-8000-000000000001"
	mc, err := s.Do(Request{Op: "create", Project: "MatrixProj", Platform: "codex", Native: mNative, Secret: "s-m", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "codex", Native: mNative, Secret: "s-m", Challenge: mc.Challenge}); err != nil {
		t.Fatal(err)
	}
	proj := mc.Project

	g1, err := s.AdminGroupCreate(Request{Project: proj, GroupID: "ops", GroupName: "运维组"})
	if err != nil {
		t.Fatal(err)
	}
	g2, err := s.AdminGroupCreate(Request{Project: proj, GroupID: "empty", GroupName: "空组"})
	if err != nil {
		t.Fatal(err)
	}

	// PENDING member in g1 blocks group-delete.
	pendResp, err := s.Do(Request{Op: "join", Project: proj, Platform: "claude", Native: "50000000-0000-4000-8000-000000000002", Secret: "s-p", Alias: "pend1", GroupID: g1.Group.GroupID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminGroupDelete(proj, g1.Group.GroupID); GroupErrorCode(err) != "group_not_empty" {
		t.Fatalf("expected group_not_empty for PENDING member, got %v", err)
	}
	// Assign PENDING member between groups via single --target and batch --members.
	if _, err := s.AdminGroupAssignMember(Request{Project: proj, GroupID: g2.Group.GroupID, Target: "@pend1"}); err != nil {
		t.Fatalf("assign PENDING via --target failed: %v", err)
	}
	if _, err := s.AdminGroupAssignMember(Request{Project: proj, GroupID: g1.Group.GroupID, MemberAliases: "@pend1"}); err != nil {
		t.Fatalf("assign PENDING via --members failed: %v", err)
	}
	// Assign rejects @master.
	if _, err := s.AdminGroupAssignMember(Request{Project: proj, GroupID: g1.Group.GroupID, Target: "@pm"}); GroupErrorCode(err) != "group_invalid_field" {
		t.Fatalf("expected group_invalid_field for assigning @pm, got %v", err)
	}

	// HANDOFF member blocks group-delete and can still be reassigned.
	hMem := newGroupTestMember(t, s, proj, "claude", "50000000-0000-4000-8000-000000000003", "s-h", "hand1", g2.Group.GroupID)
	ver, _ := s.version(proj)
	if _, err := s.Do(Request{Op: "leave", State: "begin", Project: proj, ID: hMem.ID, Limit: int(ver), Platform: "claude", Native: "50000000-0000-4000-8000-000000000003", Secret: "s-h"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminGroupDelete(proj, g2.Group.GroupID); GroupErrorCode(err) != "group_not_empty" {
		t.Fatalf("expected group_not_empty for HANDOFF member, got %v", err)
	}
	if _, err := s.AdminGroupAssignMember(Request{Project: proj, GroupID: g1.Group.GroupID, Target: "@hand1"}); err != nil {
		t.Fatalf("assign HANDOFF via --target failed: %v", err)
	}
	if _, err := s.AdminGroupDelete(proj, g2.Group.GroupID); err != nil {
		t.Fatalf("delete now-empty g2 failed: %v", err)
	}

	// Verify g1 group stats in ReadDashboardWithNames (READY lead + PENDING + HANDOFF + unsettled/UNKNOWN mail).
	lead := newGroupTestMember(t, s, proj, "claude", "50000000-0000-4000-8000-000000000004", "s-lead", "opslead", g1.Group.GroupID)
	succ := newGroupTestMember(t, s, proj, "codex", "50000000-0000-4000-8000-000000000005", "s-succ", "opssucc", "")
	if _, err := s.AdminGroupSetLead(Request{Project: proj, GroupID: g1.Group.GroupID, Target: "@opslead"}); err != nil {
		t.Fatal(err)
	}
	// Send 1 queued + 1 UNKNOWN message addressed to @group:ops.
	r1 := formatReqID(time.Now().Unix())
	rsv1, err := s.Do(Request{Op: "resolve", Platform: "codex", Native: mNative, Secret: "s-m", Target: "@group:ops"})
	if err != nil {
		t.Fatal(err)
	}
	msg1, err := s.Do(Request{Op: "send", Platform: "codex", Native: mNative, Secret: "s-m", Target: "@group:ops", Query: rsv1.Target, Route: rsv1.Route, ID: r1, MsgType: "task", Text: "ops msg 1"})
	if err != nil {
		t.Fatal(err)
	}
	r2 := formatReqID(time.Now().Unix())
	msg2, err := s.Do(Request{Op: "send", Platform: "codex", Native: mNative, Secret: "s-m", Target: "@group:ops", Query: rsv1.Target, Route: rsv1.Route, ID: r2, MsgType: "update", Text: "ops msg 2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_at=unixepoch(),unknown_reason='ACK_TIMEOUT' WHERE id=?`, msg2.ID); err != nil {
		t.Fatal(err)
	}

	dash, err := ReadDashboardWithNames(context.Background(), dbPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(dash) != 1 || len(dash[0].Groups) != 1 {
		t.Fatalf("expected 1 project with 1 group, got %+v", dash)
	}
	dg := dash[0].Groups[0]
	if dg.GroupID != "ops" || dg.LeadAlias != "opslead" || dg.LeadEpoch != 2 || dg.MemberCount != 3 || dg.PendingVerifyCount != 1 || dg.UnsettledMailCount != 2 || dg.UnknownMailCount != 1 {
		t.Fatalf("unexpected DashboardGroup stats: %+v", dg)
	}

	// Single-message takeover requires a dispatched message (ACKED/UNKNOWN/ATTEMPTED) and preserves target_address='@group:ops'.
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ACKED',acked_at=unixepoch() WHERE id=?`, msg1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "takeover-authorize", Project: proj, ID: msg1.ID, Target: "@opssucc", ExpectedEpoch: 1, Platform: "codex", Native: mNative, Secret: "s-m"}); err != nil {
		t.Fatalf("takeover-authorize msg1 failed: %v", err)
	}
	if _, err := s.Do(Request{Op: "takeover", Project: proj, ID: msg1.ID, ExpectedEpoch: 1, Platform: "codex", Native: "50000000-0000-4000-8000-000000000005", Secret: "s-succ"}); err != nil {
		t.Fatalf("takeover msg1 failed: %v", err)
	}
	var addr1, target1 string
	_ = s.db.QueryRow(`SELECT target_address,target_id FROM mail_messages WHERE id=?`, msg1.ID).Scan(&addr1, &target1)
	if addr1 != "@group:ops" || target1 != succ.ID {
		t.Fatalf("single takeover lost @group address or owner: addr=%q target=%q want @group:ops / %q", addr1, target1, succ.ID)
	}

	// Whole-session takeover also preserves target_address='@group:ops' AND vacates lead!
	succ2 := newGroupTestMember(t, s, proj, "codex", "50000000-0000-4000-8000-000000000006", "s-succ2", "opssucc2", "")
	if _, err := s.AdminSessionTakeoverAuthorizeWithOptions(proj, "@opslead", "TEST", false); err != nil {
		t.Fatalf("session-takeover-authorize failed: %v", err)
	}
	if _, err := s.Do(Request{Op: "session-takeover", Project: proj, Target: "@opslead", Platform: "codex", Native: "50000000-0000-4000-8000-000000000006", Secret: "s-succ2"}); err != nil {
		t.Fatalf("session-takeover failed: %v", err)
	}
	var addr2, target2 string
	_ = s.db.QueryRow(`SELECT target_address,target_id FROM mail_messages WHERE id=?`, msg2.ID).Scan(&addr2, &target2)
	if addr2 != "@group:ops" || target2 != succ2.ID {
		t.Fatalf("session takeover lost @group address or owner: addr=%q target=%q want @group:ops / %q", addr2, target2, succ2.ID)
	}
	var leadAfter string
	_ = s.db.QueryRow(`SELECT lead_member_id FROM groups WHERE project=? AND group_id='ops'`, proj).Scan(&leadAfter)
	if leadAfter != "" {
		t.Fatalf("session takeover of lead should vacate group lead, got %q", leadAfter)
	}
	_ = pendResp
	_ = lead
}

func formatReqID(now int64) string {
	return string(append([]byte{}, []byte(itoa(now)+"-"+uid())...))
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func sha256Hex(s string) string {
	return "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
}

func TestAdminGroupNotifyAndCoalesceAndDashboardReceipt(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "team.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	cr, err := s.Do(Request{Op: "create", Project: "NotifyProj", Platform: "claude", Native: "70000000-0000-4000-8000-000000000001", Secret: "s-pm", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "claude", Native: "70000000-0000-4000-8000-000000000001", Secret: "s-pm", Challenge: cr.Challenge}); err != nil {
		t.Fatal(err)
	}
	proj := cr.Project
	agyLead := newGroupTestMember(t, s, proj, "codex", "70000000-0000-4000-8000-000000000002", "s-agy", "lead1", "")
	if _, err := s.db.Exec(`UPDATE members SET platform='antigravity',peer='' WHERE id=?`, agyLead.ID); err != nil {
		t.Fatal(err)
	}

	// First push creates QUEUED notification on center (claude) and agy_sidecar (antigravity).
	res1, err := s.AdminGroupNotify(Request{Project: proj, MemberAliases: "@pm,lead1,pm", Text: "first notice"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res1.Messages) != 2 {
		t.Fatalf("expected 2 unique notified targets, got %+v", res1.Messages)
	}
	var pmMsgID string
	for _, m := range res1.Messages {
		if m.To == "pm" {
			pmMsgID = m.ID
			if m.Route != "center" || m.From != SystemDashboardSenderAlias || m.MsgType != "notification" {
				t.Fatalf("unexpected pm notice: %+v", m)
			}
		} else if m.To == "lead1" && m.Route != "agy_sidecar" {
			t.Fatalf("expected agy_sidecar route for lead1, got %+v", m)
		}
	}

	// Second push while QUEUED coalesces in place (count stays 1 per target, text updates).
	res2, err := s.AdminGroupNotify(Request{Project: proj, MemberAliases: "pm", Text: "updated notice"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Messages) != 1 || res2.Messages[0].ID != pmMsgID {
		t.Fatalf("expected coalesced message ID %s, got %+v", pmMsgID, res2.Messages)
	}
	var cnt int
	var text string
	if err := s.db.QueryRow(`SELECT COUNT(*),MIN(text) FROM mail_messages WHERE project=? AND target_id=(SELECT id FROM members WHERE project=? AND alias='pm') AND sender_id=?`, proj, proj, SystemDashboardSenderID).Scan(&cnt, &text); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 || text != "updated notice" {
		t.Fatalf("coalesce mismatch: cnt=%d text=%q", cnt, text)
	}

	// Recipient can next, inbox (From=dashboard), ack, consume without incrementing mail_stats.consumed.
	nextResp, err := s.Do(Request{Op: "next", Platform: "claude", Native: "70000000-0000-4000-8000-000000000001", Secret: "s-pm"})
	if err != nil || len(nextResp.Messages) != 1 || nextResp.Messages[0].From != "dashboard" || nextResp.Messages[0].ID != pmMsgID {
		t.Fatalf("next failed: resp=%+v err=%v", nextResp, err)
	}
	inboxResp, err := s.Do(Request{Op: "inbox", Platform: "claude", Native: "70000000-0000-4000-8000-000000000001", Secret: "s-pm", ID: pmMsgID})
	if err != nil || len(inboxResp.Messages) != 1 || inboxResp.Messages[0].From != "dashboard" || inboxResp.Messages[0].Text != "updated notice" {
		t.Fatalf("inbox failed: resp=%+v err=%v", inboxResp, err)
	}
	if _, err := s.Do(Request{Op: "ack", Platform: "claude", Native: "70000000-0000-4000-8000-000000000001", Secret: "s-pm", ID: pmMsgID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "consume", Platform: "claude", Native: "70000000-0000-4000-8000-000000000001", Secret: "s-pm", ID: pmMsgID}); err != nil {
		t.Fatal(err)
	}
	var statConsumed int64
	_ = s.db.QueryRow(`SELECT COALESCE((SELECT consumed FROM mail_stats WHERE project=?),0)`, proj).Scan(&statConsumed)
	if statConsumed != 0 {
		t.Fatalf("system dashboard notification must not increment mail_stats.consumed, got %d", statConsumed)
	}

	// Dashboard snapshot exposes live GroupSyncNotices status.
	dash, err := ReadDashboardWithNames(context.Background(), dbPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(dash) != 1 || len(dash[0].GroupSyncNotices) != 2 {
		t.Fatalf("expected 2 GroupSyncNotices, got %+v", dash[0].GroupSyncNotices)
	}
	var foundPM, foundLead bool
	for _, n := range dash[0].GroupSyncNotices {
		if n.Alias == "pm" && n.State == "CONSUMED" && n.ConsumedAt > 0 {
			foundPM = true
		}
		if n.Alias == agyLead.Alias && n.State == "QUEUED" {
			foundLead = true
		}
	}
	if !foundPM || !foundLead {
		t.Fatalf("unexpected GroupSyncNotices: %+v", dash[0].GroupSyncNotices)
	}
}
