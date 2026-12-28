package lan

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const (
	// TeamCodePrefix identifies the versioned AgentLink team code format.
	TeamCodePrefix = "agt1:"
	// TeamCodeVersion is the only supported TeamCode schema version.
	TeamCodeVersion = 1
	minTeamSecret   = 32
	maxTeamCodeLen  = 8192
)

// TeamCode carries the shared configuration used by machines to join a team.
// TeamSecret is sensitive and must never appear in error messages.
type TeamCode struct {
	Version        int      `json:"version"`
	TeamName       string   `json:"team_name"`
	TeamSecret     string   `json:"team_secret"`
	InviteToken    string   `json:"invite_token,omitempty"`
	DirectoryURL   string   `json:"directory_url,omitempty"`
	BootstrapAddrs []string `json:"bootstrap_addrs,omitempty"`
}

// GenerateTeamSecret generates 32 cryptographically random bytes encoded as
// 64 lowercase hex characters.
func GenerateTeamSecret() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", errors.New("lan: failed to generate team secret")
	}
	return hex.EncodeToString(buf[:]), nil
}

// EncodeTeamCode validates tc and encodes it as "agt1:<raw-base64url-json>".
func EncodeTeamCode(tc TeamCode) (string, error) {
	if err := validateTeamCode(tc); err != nil {
		return "", err
	}
	raw, err := json.Marshal(tc)
	if err != nil {
		return "", errors.New("lan: failed to encode team code")
	}
	return TeamCodePrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodeTeamCode trims surrounding whitespace/quotes/angle brackets, removes
// embedded ASCII whitespace, verifies the "agt1:" prefix, strictly decodes
// base64url and JSON (rejecting unknown fields and trailing data), and validates
// every field. Errors never echo TeamSecret or raw payload.
func DecodeTeamCode(raw string) (TeamCode, error) {
	s := cleanPastedCode(raw)
	if s == "" {
		return TeamCode{}, errors.New("团队入网码为空，请粘贴以 agt1: 开头的完整入网码。")
	}
	if len(s) > maxTeamCodeLen {
		return TeamCode{}, errors.New("团队入网码长度超出上限，请确认只粘贴了单个 agt1: 入网码。")
	}
	if strings.HasPrefix(s, JoinCodePrefix) {
		return TeamCode{}, errors.New("你粘贴的是项目加入码（agl1:），这里需要团队入网码（agt1:）；请改用「兜底：粘贴 agl1: 加入码」入口。")
	}
	if !strings.HasPrefix(s, TeamCodePrefix) {
		return TeamCode{}, errors.New("团队入网码格式不正确：需要以 agt1: 开头，请检查是否复制完整。")
	}
	encoded := strings.TrimPrefix(s, TeamCodePrefix)
	if encoded == "" {
		return TeamCode{}, errors.New("团队入网码内容为空，请重新复制完整的 agt1: 入网码。")
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return TeamCode{}, errors.New("团队入网码解码失败（Base64 无效），请确认粘贴完整且未被截断。")
	}

	var tc TeamCode
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tc); err != nil {
		return TeamCode{}, errors.New("团队入网码内容无效，请确认粘贴完整且未被修改。")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return TeamCode{}, errors.New("团队入网码包含多余内容，请确认只粘贴了单个 agt1: 入网码。")
	}
	if err := validateTeamCode(tc); err != nil {
		return TeamCode{}, err
	}
	return tc, nil
}

func cleanPastedCode(raw string) string {
	s := strings.TrimSpace(raw)
	for s != "" {
		var trimmed string
		switch {
		case len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"':
			trimmed = s[1 : len(s)-1]
		case len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'':
			trimmed = s[1 : len(s)-1]
		case len(s) >= 2 && s[0] == '`' && s[len(s)-1] == '`':
			trimmed = s[1 : len(s)-1]
		case len(s) >= 2 && s[0] == '<' && s[len(s)-1] == '>':
			trimmed = s[1 : len(s)-1]
		case strings.HasPrefix(s, "“") && strings.HasSuffix(s, "”") && len(s) >= len("“")+len("”"):
			trimmed = strings.TrimSuffix(strings.TrimPrefix(s, "“"), "”")
		case strings.HasPrefix(s, "‘") && strings.HasSuffix(s, "’") && len(s) >= len("‘")+len("’"):
			trimmed = strings.TrimSuffix(strings.TrimPrefix(s, "‘"), "’")
		default:
			goto stripWS
		}
		s = strings.TrimSpace(trimmed)
	}
stripWS:
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n', '\v', '\f':
			continue
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func validateTeamCode(tc TeamCode) error {
	if tc.Version != TeamCodeVersion {
		return errors.New("lan: unsupported team code version")
	}
	if strings.TrimSpace(tc.TeamName) == "" {
		return errors.New("lan: team_name is required")
	}
	if len(tc.TeamSecret) < minTeamSecret || strings.TrimSpace(tc.TeamSecret) != tc.TeamSecret {
		return errors.New("lan: team_secret must be at least 32 characters without surrounding whitespace")
	}
	if tc.InviteToken != "" {
		if len(tc.InviteToken) < minTeamSecret || strings.TrimSpace(tc.InviteToken) != tc.InviteToken {
			return errors.New("lan: invite_token must be at least 32 characters without surrounding whitespace")
		}
	}
	if tc.DirectoryURL != "" {
		if err := validateDirectoryURL(tc.DirectoryURL); err != nil {
			return err
		}
	}
	for _, addr := range tc.BootstrapAddrs {
		if !isValidHostPort(addr) {
			return errors.New("lan: invalid bootstrap_addrs entry")
		}
	}
	return nil
}
