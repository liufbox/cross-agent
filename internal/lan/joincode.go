package lan

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
)

const (
	// JoinCodePrefix identifies the versioned AgentLink LAN join code format.
	JoinCodePrefix = "agl1:"
	// JoinCodeVersion is the only supported JoinCode schema version.
	JoinCodeVersion = 1
	maxJoinCodeLen  = 8192
)

// JoinCode carries everything a worker needs to discover and authenticate to
// a LAN center. JoinToken is sensitive and must never appear in error messages.
type JoinCode struct {
	Version      int      `json:"version"`
	ProjectID    string   `json:"project_id"`
	ProjectName  string   `json:"project_name"`
	Locator      string   `json:"locator"`
	CenterPin    string   `json:"center_pin"`
	CenterAddrs  []string `json:"center_addrs"`
	JoinToken    string   `json:"join_token"`
	LanEpoch     int64    `json:"lan_epoch"`
	DirectoryURL string   `json:"directory_url,omitempty"`
}

// EncodeJoinCode validates jc and encodes it as "agl1:<raw-base64url-json>".
func EncodeJoinCode(jc JoinCode) (string, error) {
	if err := validateJoinCode(jc); err != nil {
		return "", err
	}
	raw, err := json.Marshal(jc)
	if err != nil {
		return "", errors.New("lan: failed to encode join code")
	}
	return JoinCodePrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodeJoinCode trims surrounding whitespace/quotes/angle brackets, removes
// embedded ASCII whitespace, verifies the "agl1:" prefix, strictly decodes
// base64url and JSON (rejecting unknown fields and trailing data), and validates
// every field. Errors never echo JoinToken or raw payload.
func DecodeJoinCode(raw string) (JoinCode, error) {
	s := cleanPastedCode(raw)
	if s == "" {
		return JoinCode{}, errors.New("项目加入码为空，请粘贴以 agl1: 开头的完整加入码。")
	}
	if len(s) > maxJoinCodeLen {
		return JoinCode{}, errors.New("项目加入码长度超出上限，请确认只粘贴了单个 agl1: 加入码。")
	}
	if strings.HasPrefix(s, TeamCodePrefix) {
		return JoinCode{}, errors.New("你粘贴的是团队入网码（agt1:），这里需要项目加入码（agl1:）；请改用「加入团队（agt1:）」入口。")
	}
	if !strings.HasPrefix(s, JoinCodePrefix) {
		return JoinCode{}, errors.New("项目加入码格式不正确：需要以 agl1: 开头，请检查是否复制完整。")
	}
	encoded := strings.TrimPrefix(s, JoinCodePrefix)
	if encoded == "" {
		return JoinCode{}, errors.New("项目加入码内容为空，请重新复制完整的 agl1: 加入码。")
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return JoinCode{}, errors.New("项目加入码解码失败（Base64 无效），请确认粘贴完整且未被截断。")
	}

	var jc JoinCode
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&jc); err != nil {
		return JoinCode{}, errors.New("项目加入码内容无效，请确认粘贴完整且未被修改。")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return JoinCode{}, errors.New("项目加入码包含多余内容，请确认只粘贴了单个 agl1: 加入码。")
	}
	if err := validateJoinCode(jc); err != nil {
		return JoinCode{}, err
	}
	return jc, nil
}

func validateJoinCode(jc JoinCode) error {
	if jc.Version != JoinCodeVersion {
		return errors.New("lan: unsupported join code version")
	}
	if !isCanonicalUUID(jc.ProjectID) {
		return errors.New("lan: project_id must be a canonical lowercase UUID")
	}
	if strings.TrimSpace(jc.ProjectName) == "" {
		return errors.New("lan: project_name is required")
	}
	if strings.TrimSpace(jc.Locator) == "" {
		return errors.New("lan: locator is required")
	}
	if !isHex64(jc.CenterPin) {
		return errors.New("lan: center_pin must be 64 lowercase hex characters")
	}
	if strings.TrimSpace(jc.JoinToken) == "" {
		return errors.New("lan: join_token is required")
	}
	if jc.LanEpoch < 1 {
		return errors.New("lan: lan_epoch must be >= 1")
	}
	if len(jc.CenterAddrs) == 0 && jc.DirectoryURL == "" {
		return errors.New("lan: at least one center_addr or directory_url is required")
	}
	for _, addr := range jc.CenterAddrs {
		if !isValidHostPort(addr) {
			return errors.New("lan: invalid center_addrs entry")
		}
	}
	if jc.DirectoryURL != "" {
		if err := validateDirectoryURL(jc.DirectoryURL); err != nil {
			return err
		}
	}
	return nil
}

func isCanonicalUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isValidHostPort(addr string) bool {
	if addr == "" || strings.TrimSpace(addr) != addr {
		return false
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if strings.ContainsAny(host, " \t\r\n") {
		return false
	}
	_, ok := parseStrictPort(portStr)
	return ok
}

func parseStrictPort(s string) (int, bool) {
	if s == "" || len(s) > 5 {
		return 0, false
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 65535 {
		return 0, false
	}
	return p, true
}

func validateDirectoryURL(raw string) error {
	if strings.TrimSpace(raw) != raw {
		return errors.New("lan: directory_url must not contain surrounding whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("lan: invalid directory_url")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("lan: directory_url scheme must be http or https")
	}
	if u.Host == "" || u.Hostname() == "" || u.Opaque != "" {
		return errors.New("lan: directory_url must include a host")
	}
	if u.Port() != "" {
		if _, ok := parseStrictPort(u.Port()); !ok {
			return errors.New("lan: invalid directory_url port")
		}
	}
	if u.User != nil {
		return errors.New("lan: directory_url must not contain userinfo")
	}
	if u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "?") {
		return errors.New("lan: directory_url must not contain a query string")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("lan: directory_url must not contain a fragment")
	}
	return nil
}
