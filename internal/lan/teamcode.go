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

// DecodeTeamCode trims surrounding whitespace, verifies the "agt1:" prefix,
// strictly decodes base64url and JSON (rejecting unknown fields and trailing
// data), and validates every field. Errors never echo TeamSecret.
func DecodeTeamCode(raw string) (TeamCode, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return TeamCode{}, errors.New("lan: empty team code")
	}
	if len(s) > maxTeamCodeLen {
		return TeamCode{}, errors.New("lan: team code exceeds maximum length")
	}
	if !strings.HasPrefix(s, TeamCodePrefix) {
		return TeamCode{}, errors.New("lan: team code must start with agt1:")
	}
	encoded := strings.TrimPrefix(s, TeamCodePrefix)
	if encoded == "" {
		return TeamCode{}, errors.New("lan: empty team code payload")
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return TeamCode{}, errors.New("lan: invalid team code encoding")
	}

	var tc TeamCode
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tc); err != nil {
		return TeamCode{}, errors.New("lan: invalid team code payload")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return TeamCode{}, errors.New("lan: unexpected trailing data in team code")
	}
	if err := validateTeamCode(tc); err != nil {
		return TeamCode{}, err
	}
	return tc, nil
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
