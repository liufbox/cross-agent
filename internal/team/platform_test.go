package team

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func registerTestPlatform(t *testing.T, spec PlatformSpec) {
	t.Helper()
	prev, existed := platformSpecs[spec.ID]
	platformSpecs[spec.ID] = clonePlatformSpec(spec)
	if err := validatePlatformSpecs(platformSpecs); err != nil {
		if existed {
			platformSpecs[spec.ID] = prev
		} else {
			delete(platformSpecs, spec.ID)
		}
		t.Fatalf("invalid test platform spec %q: %v", spec.ID, err)
	}
	t.Cleanup(func() {
		if existed {
			platformSpecs[spec.ID] = prev
		} else {
			delete(platformSpecs, spec.ID)
		}
	})
}

func mockExtSpec() PlatformSpec {
	return PlatformSpec{
		ID:                          "mock_ext",
		DisplayName:                 "MockExt",
		SameMachineNativeBypass:     false,
		DefaultRoute:                "center",
		DefaultCenterDeliveryMethod: "mock_queue",
		AllowedDeliveryMethods:      []string{"mock_queue", "mock_direct"},
		MeasuredDeliveryMethods:     []string{"mock_queue"},
		DeliveryMethodLeaseSeconds: map[string]int64{
			"mock_queue": 480,
		},
		UnknownReasons: []UnknownReasonSpec{
			{
				Code:         "MOCK_QUEUE_FAILED",
				Routes:       []string{"center"},
				ReporterRule: "target",
				AnomalyKind:  "DELIVERY_FAILED",
			},
		},
	}
}

func TestPlatformRegistryInvariantsAndDeepCopy(t *testing.T) {
	// Duplicate delivery method must fail validation.
	dupMethod := map[string]PlatformSpec{
		"codex":  platformSpecs["codex"],
		"claude": platformSpecs["claude"],
		"other": {
			ID:                          "other",
			DefaultRoute:                "center",
			DefaultCenterDeliveryMethod: "codex_queue",
			AllowedDeliveryMethods:      []string{"codex_queue"},
		},
	}
	if err := validatePlatformSpecs(dupMethod); err == nil {
		t.Fatal("expected duplicate delivery_method validation error")
	}

	// Reason colliding with generic code must fail validation.
	dupReason := map[string]PlatformSpec{
		"other": {
			ID:                          "other",
			DefaultRoute:                "center",
			DefaultCenterDeliveryMethod: "other_queue",
			AllowedDeliveryMethods:      []string{"other_queue"},
			UnknownReasons: []UnknownReasonSpec{
				{Code: "MODEL_REFUSAL", Routes: []string{"center"}, ReporterRule: "target"},
			},
		},
	}
	if err := validatePlatformSpecs(dupReason); err == nil {
		t.Fatal("expected generic reason collision validation error")
	}

	// DefaultRoute == "center" with empty DefaultCenterDeliveryMethod must fail validation.
	emptyDefault := map[string]PlatformSpec{
		"other": {
			ID:                     "other",
			DefaultRoute:           "center",
			AllowedDeliveryMethods: []string{"other_queue"},
		},
	}
	if err := validatePlatformSpecs(emptyDefault); err == nil {
		t.Fatal("expected empty default_center_delivery_method validation error")
	}

	// Non-canonical spec.ID (uppercase/whitespace) must fail validation.
	nonCanonical := map[string]PlatformSpec{
		"codex": {
			ID:                          " CODEX ",
			DefaultRoute:                "center",
			DefaultCenterDeliveryMethod: "codex_queue",
			AllowedDeliveryMethods:      []string{"codex_queue"},
		},
	}
	if err := validatePlatformSpecs(nonCanonical); err == nil {
		t.Fatal("expected non-canonical platform ID validation error")
	}

	// Invalid route enum in UnknownReasonSpec and invalid delivery method charset must fail.
	badRoute := map[string]PlatformSpec{
		"other": {
			ID:                          "other",
			DefaultRoute:                "center",
			DefaultCenterDeliveryMethod: "other_queue",
			AllowedDeliveryMethods:      []string{"other_queue"},
			UnknownReasons: []UnknownReasonSpec{
				{Code: "OTHER_FAIL", Routes: []string{"bogus"}, ReporterRule: "target"},
			},
		},
	}
	if err := validatePlatformSpecs(badRoute); err == nil {
		t.Fatal("expected invalid unknown reason route validation error")
	}
	badMethod := map[string]PlatformSpec{
		"other": {
			ID:                          "other",
			DefaultRoute:                "center",
			DefaultCenterDeliveryMethod: "bad method'!",
			AllowedDeliveryMethods:      []string{"bad method'!"},
		},
	}
	if err := validatePlatformSpecs(badMethod); err == nil {
		t.Fatal("expected invalid delivery method charset validation error")
	}

	// Deep-copy isolation: mutating returned slices, map, and nested route slices
	// must not affect subsequent lookups.
	spec, ok := LookupPlatform("codex")
	if !ok {
		t.Fatal("codex spec missing")
	}
	spec.AllowedDeliveryMethods[0] = "tampered"
	spec.MeasuredDeliveryMethods[0] = "tampered"
	spec.DeliveryMethodLeaseSeconds["codex_queue"] = 1
	spec.UnknownReasons[0].Code = "TAMPERED"
	spec.UnknownReasons[0].Routes[0] = "tampered"

	fresh, ok := LookupPlatform("codex")
	if !ok {
		t.Fatal("codex spec missing after tamper")
	}
	if fresh.AllowedDeliveryMethods[0] != "codex_thread" ||
		fresh.MeasuredDeliveryMethods[0] != "codex_queue" ||
		fresh.DeliveryMethodLeaseSeconds["codex_queue"] != 600 ||
		fresh.UnknownReasons[0].Code != "CODEX_QUEUE_TIMEOUT" ||
		fresh.UnknownReasons[0].Routes[0] != "native" {
		t.Fatalf("platform registry was mutated via returned copy: %+v", fresh)
	}

	// Per-method lease preserves codex_queue=600 vs codex_thread=300.
	if got := mailAttemptLeaseSeconds("codex_queue"); got != 600 {
		t.Fatalf("codex_queue lease = %d, want 600", got)
	}
	if got := mailAttemptLeaseSeconds("codex_thread"); got != 300 {
		t.Fatalf("codex_thread lease = %d, want 300", got)
	}
}

func TestPlatformRegistryMockFourthPlatformLifecycle(t *testing.T) {
	registerTestPlatform(t, mockExtSpec())

	dbPath := filepath.Join(t.TempDir(), "team.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Generic identity checks still run before platform rules (e.g. retired: prefix).
	if _, err := s.Do(Request{Op: "create", Project: "MockProj", Platform: "mock_ext", Native: "retired:abc", Secret: "s1"}); err == nil {
		t.Fatal("expected retired: native identity to be rejected")
	}

	// Create + verify mock_ext #1 (main).
	m1, err := s.Do(Request{Op: "create", Project: "MockProj", Platform: "mock_ext", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m1", Alias: "m1"})
	if err != nil {
		t.Fatalf("create mock_ext m1: %v", err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: m1.Project, Platform: "mock_ext", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m1", Challenge: m1.Challenge}); err != nil {
		t.Fatalf("verify mock_ext m1: %v", err)
	}

	// Join + verify mock_ext #2 on the same machine.
	m2, err := s.Do(Request{Op: "join", Project: m1.Project, Platform: "mock_ext", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-m2", Alias: "m2"})
	if err != nil {
		t.Fatalf("join mock_ext m2: %v", err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: m1.Project, Platform: "mock_ext", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-m2", Challenge: m2.Challenge}); err != nil {
		t.Fatalf("verify mock_ext m2: %v", err)
	}

	// Join + verify codex member.
	cx, err := s.Do(Request{Op: "join", Project: m1.Project, Platform: "codex", Native: "33333333-3333-4333-8333-333333333333", Secret: "s-cx", Alias: "cx1"})
	if err != nil {
		t.Fatalf("join codex: %v", err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: m1.Project, Platform: "codex", Native: "33333333-3333-4333-8333-333333333333", Secret: "s-cx", Challenge: cx.Challenge}); err != nil {
		t.Fatalf("verify codex: %v", err)
	}

	// Same-machine mock_ext -> mock_ext is allowed through center when SameMachineNativeBypass == false.
	res, err := s.Do(Request{Op: "resolve", Project: m1.Project, Platform: "mock_ext", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m1", Target: "@m2"})
	if err != nil || res.Route != "center" {
		t.Fatalf("mock_ext same-machine resolve = %+v, err=%v; want route=center", res, err)
	}
	now := time.Now().Unix()
	req1 := uid()
	sent1, err := s.Do(Request{
		Op: "send", Project: m1.Project, Platform: "mock_ext", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m1",
		ID: int64ToStr(now) + "-" + req1, Target: "@m2", Query: res.Target, Route: "center", Text: "hello mock peer",
	})
	if err != nil {
		t.Fatalf("mock_ext send to m2: %v", err)
	}

	// Preserve historical non-empty delivery_method across mailNext and verify CLAIMED event matches.
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='mock_direct' WHERE id=?`, sent1.ID); err != nil {
		t.Fatal(err)
	}
	nextResp, err := s.Do(Request{Op: "next", Project: m1.Project, Platform: "mock_ext", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-m2"})
	if err != nil || nextResp.ID != sent1.ID {
		t.Fatalf("mock_ext next = %+v, err=%v; want id=%s", nextResp, err, sent1.ID)
	}
	if nextResp.Messages[0].DeliveryMethod != "mock_direct" {
		t.Fatalf("next DeliveryMethod = %q, want mock_direct", nextResp.Messages[0].DeliveryMethod)
	}
	var claimedEventMethod string
	if err := s.db.QueryRow(`SELECT delivery_method FROM mail_events WHERE message_id=? AND event='CLAIMED' ORDER BY id DESC LIMIT 1`, sent1.ID).Scan(&claimedEventMethod); err != nil {
		t.Fatal(err)
	}
	if claimedEventMethod != "mock_direct" {
		t.Fatalf("CLAIMED event delivery_method = %q, want mock_direct", claimedEventMethod)
	}

	// call_ms on non-measured method (mock_direct) must be rejected.
	badMS := int64(42)
	if _, err := s.Do(Request{Op: "result", Project: m1.Project, Platform: "mock_ext", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-m2", ID: sent1.ID, State: "ATTEMPTED", CallMS: &badMS}); err == nil {
		t.Fatal("expected call_ms rejection for non-measured mock_direct method")
	}
	// Restore mock_queue and confirm measured call_ms + 480s lease + platform UNKNOWN reason.
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='mock_queue', state='QUEUED', claim_until=0, claimed_at=0 WHERE id=?`, sent1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "next", Project: m1.Project, Platform: "mock_ext", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-m2"}); err != nil {
		t.Fatal(err)
	}
	beforeAttempt := time.Now().Unix()
	if _, err := s.Do(Request{Op: "result", Project: m1.Project, Platform: "mock_ext", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-m2", ID: sent1.ID, State: "ATTEMPTED", CallMS: &badMS}); err != nil {
		t.Fatalf("expected mock_queue call_ms accepted, got %v", err)
	}
	var claimUntil int64
	if err := s.db.QueryRow(`SELECT claim_until FROM mail_messages WHERE id=?`, sent1.ID).Scan(&claimUntil); err != nil {
		t.Fatal(err)
	}
	if claimUntil < beforeAttempt+470 || claimUntil > beforeAttempt+490 {
		t.Fatalf("mock_queue claim_until=%d out of expected 480s window around %d", claimUntil, beforeAttempt)
	}

	// Send mock_ext -> codex so we verify cross-platform dashboard buckets & MOCK_QUEUE_FAILED rules.
	resCX, err := s.Do(Request{Op: "resolve", Project: m1.Project, Platform: "mock_ext", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m1", Target: "@cx1"})
	if err != nil || resCX.Route != "center" {
		t.Fatalf("mock_ext -> codex resolve = %+v, err=%v", resCX, err)
	}
	sent2, err := s.Do(Request{
		Op: "send", Project: m1.Project, Platform: "mock_ext", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m1",
		ID: int64ToStr(now) + "-" + uid(), Target: "@cx1", Query: resCX.Target, Route: "center", Text: "hello codex",
	})
	if err != nil {
		t.Fatalf("mock_ext -> codex send: %v", err)
	}
	if _, err := s.Do(Request{Op: "next", Project: m1.Project, Platform: "codex", Native: "33333333-3333-4333-8333-333333333333", Secret: "s-cx"}); err != nil {
		t.Fatal(err)
	}
	// Wrong platform reporter (codex) must NOT report MOCK_QUEUE_FAILED.
	if _, err := s.Do(Request{Op: "result", Project: m1.Project, Platform: "codex", Native: "33333333-3333-4333-8333-333333333333", Secret: "s-cx", ID: sent2.ID, State: "UNKNOWN", Reason: "MOCK_QUEUE_FAILED"}); err == nil {
		t.Fatal("expected codex to be rejected when reporting MOCK_QUEUE_FAILED")
	}
	// anomalyFromReason maps MOCK_QUEUE_FAILED -> DELIVERY_FAILED and SafeMailReason preserves it.
	if got := anomalyFromReason("MOCK_QUEUE_FAILED"); got != "DELIVERY_FAILED" {
		t.Fatalf("anomalyFromReason(MOCK_QUEUE_FAILED) = %q, want DELIVERY_FAILED", got)
	}
	if got := SafeMailReason("MOCK_QUEUE_FAILED"); got != "MOCK_QUEUE_FAILED" {
		t.Fatalf("SafeMailReason(MOCK_QUEUE_FAILED) = %q, want MOCK_QUEUE_FAILED", got)
	}

	// AdminGroupNotify routes mock_ext via center.
	gn, err := s.AdminGroupNotify(Request{Project: m1.Project, MemberAliases: "m2", Text: "sync note"})
	if err != nil || len(gn.Messages) != 1 || gn.Messages[0].Route != "center" {
		t.Fatalf("AdminGroupNotify for mock_ext = %+v, err=%v", gn, err)
	}

	// Dashboard communications include mock_ext_to_mock_ext and mock_ext_to_codex,
	// and preserve empty delivery_method in the "unknown" bucket.
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='' WHERE id=?`, sent2.ID); err != nil {
		t.Fatal(err)
	}
	projects, err := ReadDashboard(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 {
		t.Fatalf("expected 1 project, got %d", len(projects))
	}
	gotDirs := make(map[string][]string)
	for _, dir := range projects[0].Communications.Directions {
		var methods []string
		for _, m := range dir.Methods {
			methods = append(methods, m.Method)
		}
		gotDirs[dir.Key] = methods
	}
	if !reflect.DeepEqual(gotDirs["mock_ext_to_mock_ext"], []string{"mock_queue"}) {
		t.Fatalf("mock_ext_to_mock_ext methods = %v, want [mock_queue]", gotDirs["mock_ext_to_mock_ext"])
	}
	if !reflect.DeepEqual(gotDirs["mock_ext_to_codex"], []string{"unknown"}) {
		t.Fatalf("mock_ext_to_codex methods = %v, want [unknown]", gotDirs["mock_ext_to_codex"])
	}

	// Health counts queued center message without treating mock_ext as Claude silent drop.
	health, err := ReadHealth(context.Background(), dbPath, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(health) != 1 {
		t.Fatalf("expected 1 health project, got %d", len(health))
	}
	if len(health[0].SilentDropClaude) != 0 {
		t.Fatalf("SilentDropClaude = %+v, want empty", health[0].SilentDropClaude)
	}
	if !strings.Contains(SafeMailDeliveryMethod("mock_queue"), "mock_queue") {
		t.Fatalf("SafeMailDeliveryMethod(mock_queue) cleared valid method")
	}

	// Unrecognized historical delivery_method on mailNext must yield empty string
	// in both response and CLAIMED event while preserving DB column.
	sent3, err := s.Do(Request{
		Op: "send", Project: m1.Project, Platform: "mock_ext", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m1",
		ID: int64ToStr(now) + "-" + uid(), Target: "@m2", Query: res.Target, Route: "center", Text: "legacy method msg",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='legacy_unregistered' WHERE id=?`, sent3.ID); err != nil {
		t.Fatal(err)
	}
	// Drain the queued AdminGroupNotify message before claiming sent3.
	if _, err := s.Do(Request{Op: "next", Project: m1.Project, Platform: "mock_ext", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-m2"}); err != nil {
		t.Fatal(err)
	}
	nextLegacy, err := s.Do(Request{Op: "next", Project: m1.Project, Platform: "mock_ext", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-m2"})
	if err != nil || nextLegacy.ID != sent3.ID {
		t.Fatalf("nextLegacy = %+v err=%v", nextLegacy, err)
	}
	if nextLegacy.Messages[0].DeliveryMethod != "" {
		t.Fatalf("nextLegacy DeliveryMethod = %q, want empty", nextLegacy.Messages[0].DeliveryMethod)
	}
	var legacyEventMethod, legacyDBMethod string
	if err := s.db.QueryRow(`SELECT delivery_method FROM mail_events WHERE message_id=? AND event='CLAIMED' ORDER BY id DESC LIMIT 1`, sent3.ID).Scan(&legacyEventMethod); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT delivery_method FROM mail_messages WHERE id=?`, sent3.ID).Scan(&legacyDBMethod); err != nil {
		t.Fatal(err)
	}
	if legacyEventMethod != "" || legacyDBMethod != "legacy_unregistered" {
		t.Fatalf("legacy event=%q db=%q, want event='' db='legacy_unregistered'", legacyEventMethod, legacyDBMethod)
	}
}

func int64ToStr(v int64) string {
	return formatInt64(v)
}

func formatInt64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
