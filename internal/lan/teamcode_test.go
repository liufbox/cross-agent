package lan

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestGenerateTeamSecret(t *testing.T) {
	s1, err := GenerateTeamSecret()
	if err != nil {
		t.Fatalf("GenerateTeamSecret: %v", err)
	}
	s2, err := GenerateTeamSecret()
	if err != nil {
		t.Fatalf("GenerateTeamSecret: %v", err)
	}
	if len(s1) != 64 || !isHex64(s1) {
		t.Fatalf("secret must be 64 lowercase hex chars, got len=%d", len(s1))
	}
	if s1 == s2 {
		t.Fatal("expected distinct random team secrets")
	}
}

func TestTeamCodeRoundTrip(t *testing.T) {
	secret, err := GenerateTeamSecret()
	if err != nil {
		t.Fatal(err)
	}
	tc := TeamCode{
		Version:        1,
		TeamName:       "platform-team",
		TeamSecret:     secret,
		DirectoryURL:   "https://dir.example.invalid:8443",
		BootstrapAddrs: []string{"192.168.1.10:18443", "10.0.0.2:18443"},
	}
	encoded, err := EncodeTeamCode(tc)
	if err != nil {
		t.Fatalf("EncodeTeamCode: %v", err)
	}
	if !strings.HasPrefix(encoded, "agt1:") {
		t.Fatalf("missing agt1: prefix: %q", encoded)
	}

	// Verify snake_case wire fields.
	rawJSON, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(encoded, "agt1:"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(rawJSON, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"version", "team_name", "team_secret", "directory_url", "bootstrap_addrs"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing snake_case field %q", k)
		}
	}

	decoded, err := DecodeTeamCode("  " + encoded + "\r\n")
	if err != nil {
		t.Fatalf("DecodeTeamCode: %v", err)
	}
	if decoded.Version != tc.Version ||
		decoded.TeamName != tc.TeamName ||
		decoded.TeamSecret != tc.TeamSecret ||
		decoded.DirectoryURL != tc.DirectoryURL ||
		len(decoded.BootstrapAddrs) != len(tc.BootstrapAddrs) {
		t.Fatalf("round-trip mismatch: got %+v want %+v", decoded, tc)
	}

	// Optional fields omitted cleanly.
	minimal := TeamCode{Version: 1, TeamName: "solo", TeamSecret: secret}
	encMin, err := EncodeTeamCode(minimal)
	if err != nil {
		t.Fatalf("EncodeTeamCode minimal: %v", err)
	}
	minJSON, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(encMin, "agt1:"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(minJSON), "invite_token") {
		t.Fatalf("empty invite_token must be omitted from JSON: %s", string(minJSON))
	}
	decMin, err := DecodeTeamCode(encMin)
	if err != nil {
		t.Fatalf("DecodeTeamCode minimal: %v", err)
	}
	if decMin.DirectoryURL != "" || decMin.InviteToken != "" || len(decMin.BootstrapAddrs) != 0 {
		t.Fatalf("unexpected optional fields: %+v", decMin)
	}

	// InviteToken round-trip.
	invite, err := GenerateTeamSecret()
	if err != nil {
		t.Fatal(err)
	}
	withInvite := TeamCode{Version: 1, TeamName: "rotatable", TeamSecret: secret, InviteToken: invite}
	encInv, err := EncodeTeamCode(withInvite)
	if err != nil {
		t.Fatalf("EncodeTeamCode with InviteToken: %v", err)
	}
	decInv, err := DecodeTeamCode(encInv)
	if err != nil {
		t.Fatalf("DecodeTeamCode with InviteToken: %v", err)
	}
	if decInv.InviteToken != invite {
		t.Fatalf("InviteToken mismatch: got len=%d want len=%d", len(decInv.InviteToken), len(invite))
	}
}

func TestTeamCodeValidationAndSecretRedaction(t *testing.T) {
	const secret = "TEAM_SECRET_NEVER_LEAK_0123456789ABCDEF"

	cases := []struct {
		name string
		mod  func(*TeamCode)
	}{
		{"wrong version", func(c *TeamCode) { c.Version = 2 }},
		{"empty team name", func(c *TeamCode) { c.TeamName = "   " }},
		{"short secret", func(c *TeamCode) { c.TeamSecret = "too-short-secret" }},
		{"secret with whitespace", func(c *TeamCode) { c.TeamSecret = " " + secret }},
		{"short invite token", func(c *TeamCode) { c.InviteToken = "INVITE_NEVER_LEAK_SHORT" }},
		{"invite token with whitespace", func(c *TeamCode) { c.InviteToken = " " + secret }},
		{"dir ftp scheme", func(c *TeamCode) { c.DirectoryURL = "ftp://dir.example.invalid" }},
		{"dir query", func(c *TeamCode) { c.DirectoryURL = "https://dir.example.invalid?a=1" }},
		{"dir fragment", func(c *TeamCode) { c.DirectoryURL = "https://dir.example.invalid#frag" }},
		{"dir userinfo", func(c *TeamCode) { c.DirectoryURL = "https://user:pass@dir.example.invalid" }},
		{"bad bootstrap port zero", func(c *TeamCode) { c.BootstrapAddrs = []string{"192.168.1.1:0"} }},
		{"bad bootstrap missing port", func(c *TeamCode) { c.BootstrapAddrs = []string{"192.168.1.1"} }},
		{"bad bootstrap port range", func(c *TeamCode) { c.BootstrapAddrs = []string{"10.0.0.1:70000"} }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := TeamCode{Version: 1, TeamName: "team", TeamSecret: secret}
			tc.mod(&c)
			_, err := EncodeTeamCode(c)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "INVITE_NEVER_LEAK_SHORT") {
				t.Fatalf("error leaked secret/invite token: %v", err)
			}
		})
	}

	// Unknown JSON field rejected without leaking secret.
	unknown := `{"version":1,"team_name":"t","team_secret":"` + secret + `","extra":1}`
	raw := "agt1:" + base64.RawURLEncoding.EncodeToString([]byte(unknown))
	if _, err := DecodeTeamCode(raw); err == nil {
		t.Fatal("expected unknown field error")
	} else if strings.Contains(err.Error(), secret) {
		t.Fatalf("decode error leaked TeamSecret: %v", err)
	}

	// Trailing JSON value rejected.
	trailing := `{"version":1,"team_name":"t","team_secret":"` + secret + `"}{}`
	rawTrailing := "agt1:" + base64.RawURLEncoding.EncodeToString([]byte(trailing))
	if _, err := DecodeTeamCode(rawTrailing); err == nil {
		t.Fatal("expected trailing data error")
	}

	// Missing prefix / empty payload rejected.
	for _, bad := range []string{"", "   ", "agl1:abc", "agt1:", "agt1:!!!"} {
		if _, err := DecodeTeamCode(bad); err == nil {
			t.Fatalf("DecodeTeamCode(%q) expected error", bad)
		}
	}
	// Swapped prefix returns actionable Chinese error without leaking payload.
	if _, err := DecodeTeamCode("“agl1:" + secret + "”"); err == nil {
		t.Fatal("expected swapped prefix error")
	} else {
		if !strings.Contains(err.Error(), "项目加入码（agl1:）") || !strings.Contains(err.Error(), "团队入网码（agt1:）") {
			t.Fatalf("unexpected swapped prefix error: %v", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("swapped prefix error leaked secret: %v", err)
		}
	}
}

func TestTeamCodePasteCleaning(t *testing.T) {
	secret, err := GenerateTeamSecret()
	if err != nil {
		t.Fatal(err)
	}
	tc := TeamCode{Version: 1, TeamName: "clean-team", TeamSecret: secret}
	encoded, err := EncodeTeamCode(tc)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := encoded[:12] + "\n  \t" + encoded[12:30] + " \r\n" + encoded[30:]
	for _, raw := range []string{
		`"` + wrapped + `"`,
		`'` + wrapped + `'`,
		"`" + wrapped + "`",
		`<` + wrapped + `>`,
		`“` + wrapped + `”`,
		`‘` + wrapped + `’`,
		`  " ` + wrapped + ` "  `,
	} {
		decoded, err := DecodeTeamCode(raw)
		if err != nil {
			t.Fatalf("DecodeTeamCode(%q): %v", raw, err)
		}
		if decoded.TeamSecret != secret || decoded.TeamName != tc.TeamName {
			t.Fatalf("mismatch for %q: %+v", raw, decoded)
		}
	}
}
