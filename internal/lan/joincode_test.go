package lan

import (
	"encoding/base64"
	"strings"
	"testing"
)

func validSampleJoinCode() JoinCode {
	return JoinCode{
		Version:      1,
		ProjectID:    "11111111-2222-3333-4444-555555555555",
		ProjectName:  "demo-project",
		Locator:      "loc-abc-123",
		CenterPin:    strings.Repeat("a", 64),
		CenterAddrs:  []string{"192.168.1.20:8443", "10.0.0.5:9443"},
		JoinToken:    "super-secret-token-value",
		LanEpoch:     3,
		DirectoryURL: "https://dir.example.invalid:8443",
	}
}

func TestJoinCodeRoundTrip(t *testing.T) {
	jc := validSampleJoinCode()
	encoded, err := EncodeJoinCode(jc)
	if err != nil {
		t.Fatalf("EncodeJoinCode: %v", err)
	}
	if !strings.HasPrefix(encoded, "agl1:") {
		t.Fatalf("missing agl1: prefix: %q", encoded)
	}
	decoded, err := DecodeJoinCode("  " + encoded + "\r\n")
	if err != nil {
		t.Fatalf("DecodeJoinCode: %v", err)
	}
	if decoded.Version != jc.Version ||
		decoded.ProjectID != jc.ProjectID ||
		decoded.ProjectName != jc.ProjectName ||
		decoded.Locator != jc.Locator ||
		decoded.CenterPin != jc.CenterPin ||
		decoded.JoinToken != jc.JoinToken ||
		decoded.LanEpoch != jc.LanEpoch ||
		decoded.DirectoryURL != jc.DirectoryURL ||
		len(decoded.CenterAddrs) != len(jc.CenterAddrs) {
		t.Fatalf("round-trip mismatch: got %+v want %+v", decoded, jc)
	}
}

func TestJoinCodeValidationAndSecretRedaction(t *testing.T) {
	const secret = "SECRET_SHOULD_NOT_LEAK_12345"

	cases := []struct {
		name string
		mod  func(*JoinCode)
	}{
		{"wrong version", func(j *JoinCode) { j.Version = 2 }},
		{"bad uuid", func(j *JoinCode) { j.ProjectID = "not-a-uuid" }},
		{"uppercase uuid", func(j *JoinCode) { j.ProjectID = "11111111-2222-3333-4444-55555555555A" }},
		{"empty project name", func(j *JoinCode) { j.ProjectName = "  " }},
		{"empty locator", func(j *JoinCode) { j.Locator = "" }},
		{"bad pin length", func(j *JoinCode) { j.CenterPin = "abcd" }},
		{"uppercase pin", func(j *JoinCode) { j.CenterPin = strings.Repeat("A", 64) }},
		{"empty token", func(j *JoinCode) { j.JoinToken = "" }},
		{"epoch zero", func(j *JoinCode) { j.LanEpoch = 0 }},
		{"bad port zero", func(j *JoinCode) { j.CenterAddrs = []string{"192.168.1.1:0"} }},
		{"bad port range", func(j *JoinCode) { j.CenterAddrs = []string{"192.168.1.1:70000"} }},
		{"missing port", func(j *JoinCode) { j.CenterAddrs = []string{"192.168.1.1"} }},
		{"no addrs and no dir", func(j *JoinCode) { j.CenterAddrs = nil; j.DirectoryURL = "" }},
		{"dir ftp scheme", func(j *JoinCode) { j.DirectoryURL = "ftp://dir.example.invalid" }},
		{"dir query", func(j *JoinCode) { j.DirectoryURL = "https://dir.example.invalid?x=1" }},
		{"dir fragment", func(j *JoinCode) { j.DirectoryURL = "https://dir.example.invalid#top" }},
		{"dir userinfo", func(j *JoinCode) { j.DirectoryURL = "https://user:pass@dir.example.invalid" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			jc := validSampleJoinCode()
			jc.JoinToken = secret
			tc.mod(&jc)
			_, err := EncodeJoinCode(jc)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked JoinToken: %v", err)
			}
		})
	}

	// Unknown JSON field rejected without leaking token.
	unknown := `{"version":1,"project_id":"11111111-2222-3333-4444-555555555555","project_name":"p","locator":"l","center_pin":"` + strings.Repeat("a", 64) + `","center_addrs":["10.0.0.1:8443"],"join_token":"` + secret + `","lan_epoch":1,"extra":true}`
	raw := "agl1:" + base64.RawURLEncoding.EncodeToString([]byte(unknown))
	if _, err := DecodeJoinCode(raw); err == nil {
		t.Fatal("expected unknown field error")
	} else if strings.Contains(err.Error(), secret) {
		t.Fatalf("decode error leaked JoinToken: %v", err)
	}

	// Missing prefix rejected.
	if _, err := DecodeJoinCode("agl2:abc"); err == nil {
		t.Fatal("expected bad prefix error")
	}
	// Swapped prefix returns actionable Chinese error without leaking payload.
	if _, err := DecodeJoinCode("<agt1:" + secret + ">"); err == nil {
		t.Fatal("expected swapped prefix error")
	} else {
		if !strings.Contains(err.Error(), "已取消团队码（agt1:）") || !strings.Contains(err.Error(), "agl1: 项目邀请码") {
			t.Fatalf("unexpected swapped prefix error: %v", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("swapped prefix error leaked secret: %v", err)
		}
	}
}

func TestJoinCodePasteCleaning(t *testing.T) {
	jc := validSampleJoinCode()
	encoded, err := EncodeJoinCode(jc)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := encoded[:15] + "\r\n  " + encoded[15:40] + "\t" + encoded[40:]
	for _, raw := range []string{
		`"` + wrapped + `"`,
		`'` + wrapped + `'`,
		"`" + wrapped + "`",
		`<` + wrapped + `>`,
		`“` + wrapped + `”`,
		`‘` + wrapped + `’`,
	} {
		decoded, err := DecodeJoinCode(raw)
		if err != nil {
			t.Fatalf("DecodeJoinCode(%q): %v", raw, err)
		}
		if decoded.ProjectID != jc.ProjectID || decoded.JoinToken != jc.JoinToken {
			t.Fatalf("mismatch for %q: %+v", raw, decoded)
		}
	}
}
