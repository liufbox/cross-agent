package directory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultTimeout is used when NewClient receives a non-positive timeout.
	DefaultTimeout = 5 * time.Second
	// MaxResponseBytes caps both request payloads and lookup response bodies
	// to match the deployed registry server's maxRequestBytes limit.
	MaxResponseBytes = 4096
	// MaxRotateRequestBytes caps the /v1/machines/rotate-invite request body.
	MaxRotateRequestBytes = 16384
	// MaxListResponseBytes caps the /v1/machines/list response body.
	MaxListResponseBytes = 256 << 10
)

var (
	// ErrNotFound indicates the registry has no active announcement for the
	// requested key/pin (missing, expired, or withdrawn).
	ErrNotFound = errors.New("directory: announcement not found")
	// ErrForbidden indicates the registry rejected the request because the
	// invite token is invalid/rotated or the caller lacks admin authorization.
	ErrForbidden = errors.New("directory: forbidden")
	// ErrRedirect indicates the server attempted an HTTP redirect, which the
	// client refuses to follow.
	ErrRedirect = errors.New("directory: redirects are not allowed")
)

// HTTPError reports an unexpected non-2xx HTTP status from the registry.
type HTTPError struct {
	StatusCode int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("directory: unexpected HTTP status %d", e.StatusCode)
}

// lookupRequest matches regserver's strict JSON schema (no JSON tags).
type lookupRequest struct {
	Key string
	Pin string
}

// listMachinesRequest matches regserver's strict JSON schema (no JSON tags).
type listMachinesRequest struct {
	TeamKey string
}

// listMachinesResponse matches regserver's strict JSON schema (no JSON tags).
type listMachinesResponse struct {
	Machines []MachineAnnouncement
}

// Client talks to agentlink-registry.service over HTTP(S).
type Client struct {
	baseURL    string
	httpClient *http.Client
	now        func() time.Time
}

// ValidateBaseURL checks that baseURL is a valid directory service URL without
// allocating an HTTP transport.
func ValidateBaseURL(baseURL string) error {
	_, err := normalizeBaseURL(baseURL)
	return err
}

// NewClient constructs a strict directory client targeting baseURL.
// Redirects are disabled and responses are capped at MaxResponseBytes.
func NewClient(baseURL string, timeout time.Duration) (*Client, error) {
	normalized, err := normalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 4
	transport.MaxIdleConnsPerHost = 2
	transport.IdleConnTimeout = 30 * time.Second
	hc := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &Client{
		baseURL:    normalized,
		httpClient: hc,
		now:        time.Now,
	}, nil
}

// Close releases idle HTTP connections held by the client's transport.
func (c *Client) Close() {
	if c != nil && c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

// Publish sends a signed announcement to POST /v1/publish.
// The deployed registry responds with 204 No Content on success.
func (c *Client) Publish(ctx context.Context, a Announcement) error {
	if ctx == nil {
		return errors.New("directory: nil context")
	}
	body, err := json.Marshal(a)
	if err != nil {
		return errors.New("directory: failed to encode announcement")
	}
	if len(body) > MaxResponseBytes {
		return errors.New("directory: announcement payload exceeds size limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/publish", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxResponseBytes))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return ErrRedirect
	}
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	return &HTTPError{StatusCode: resp.StatusCode}
}

// Lookup queries POST /v1/lookup for (key, pin), strictly decodes the JSON
// response within MaxResponseBytes, and verifies the announcement signature,
// TTL, key, pin, and address policy before returning it.
func (c *Client) Lookup(ctx context.Context, key, pin string, loopback bool) (Announcement, error) {
	if ctx == nil {
		return Announcement{}, errors.New("directory: nil context")
	}
	if !isHex64(key) || !isHex64(pin) {
		return Announcement{}, errors.New("directory: key and pin must be 64 lowercase hex characters")
	}
	body, err := json.Marshal(lookupRequest{Key: key, Pin: pin})
	if err != nil {
		return Announcement{}, errors.New("directory: failed to encode lookup request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/lookup", bytes.NewReader(body))
	if err != nil {
		return Announcement{}, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Announcement{}, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxResponseBytes))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return Announcement{}, ErrRedirect
	}
	if resp.StatusCode == http.StatusNotFound {
		return Announcement{}, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return Announcement{}, &HTTPError{StatusCode: resp.StatusCode}
	}
	if !isJSONContentType(resp.Header.Get("Content-Type")) {
		return Announcement{}, errors.New("directory: response content-type is not application/json")
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return Announcement{}, err
	}
	if len(raw) > MaxResponseBytes {
		return Announcement{}, errors.New("directory: response exceeds size limit")
	}

	var a Announcement
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return Announcement{}, errors.New("directory: invalid announcement JSON")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Announcement{}, errors.New("directory: trailing data in announcement JSON")
	}

	nowFn := c.now
	if nowFn == nil {
		nowFn = time.Now
	}
	if err := Verify(a, key, pin, nowFn(), loopback); err != nil {
		return Announcement{}, err
	}
	return a, nil
}

// RegisterMachine sends a signed MachineAnnouncement to
// POST /v1/machines/register without an invite token.
func (c *Client) RegisterMachine(ctx context.Context, a MachineAnnouncement) error {
	return c.RegisterMachineWithInvite(ctx, a, "")
}

// RegisterMachineWithInvite sends a signed MachineAnnouncement to
// POST /v1/machines/register with an optional X-AgentLink-Invite header.
// The registry responds with 204 No Content on success.
func (c *Client) RegisterMachineWithInvite(ctx context.Context, a MachineAnnouncement, inviteToken string) error {
	if ctx == nil {
		return errors.New("directory: nil context")
	}
	body, err := json.Marshal(a)
	if err != nil {
		return errors.New("directory: failed to encode machine announcement")
	}
	if len(body) > MaxResponseBytes {
		return errors.New("directory: machine announcement payload exceeds size limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/machines/register", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(inviteToken); tok != "" {
		req.Header.Set(InviteTokenHeader, tok)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxResponseBytes))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return ErrRedirect
	}
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if resp.StatusCode == http.StatusForbidden {
		return ErrForbidden
	}
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	return &HTTPError{StatusCode: resp.StatusCode}
}

// RotateInvite sends a signed RotateInviteRequest to
// POST /v1/machines/rotate-invite. The registry responds with 204 No Content
// on success.
func (c *Client) RotateInvite(ctx context.Context, rotateReq RotateInviteRequest) error {
	if ctx == nil {
		return errors.New("directory: nil context")
	}
	body, err := json.Marshal(rotateReq)
	if err != nil {
		return errors.New("directory: failed to encode rotate invite request")
	}
	if len(body) > MaxRotateRequestBytes {
		return errors.New("directory: rotate invite payload exceeds size limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/machines/rotate-invite", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxResponseBytes))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return ErrRedirect
	}
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if resp.StatusCode == http.StatusForbidden {
		return ErrForbidden
	}
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	return &HTTPError{StatusCode: resp.StatusCode}
}

// ListMachines queries POST /v1/machines/list for teamKey, caps the response
// at MaxListResponseBytes, strictly decodes the JSON envelope, and verifies
// EVERY returned MachineAnnouncement with VerifyMachine before returning.
func (c *Client) ListMachines(ctx context.Context, teamKey string, now time.Time, loopback bool) ([]MachineAnnouncement, error) {
	if ctx == nil {
		return nil, errors.New("directory: nil context")
	}
	if !isHex64(teamKey) {
		return nil, errors.New("directory: team key must be 64 lowercase hex characters")
	}
	body, err := json.Marshal(listMachinesRequest{TeamKey: teamKey})
	if err != nil {
		return nil, errors.New("directory: failed to encode list machines request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/machines/list", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxListResponseBytes))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, ErrRedirect
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPError{StatusCode: resp.StatusCode}
	}
	if !isJSONContentType(resp.Header.Get("Content-Type")) {
		return nil, errors.New("directory: response content-type is not application/json")
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxListResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxListResponseBytes {
		return nil, errors.New("directory: list machines response exceeds size limit")
	}

	var envelope listMachinesResponse
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&envelope); err != nil {
		return nil, errors.New("directory: invalid list machines JSON")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("directory: trailing data in list machines JSON")
	}
	if envelope.Machines == nil {
		return nil, errors.New("directory: missing machines array in response")
	}
	for _, m := range envelope.Machines {
		if err := VerifyMachine(m, teamKey, now, loopback); err != nil {
			return nil, err
		}
	}
	return envelope.Machines, nil
}

func normalizeBaseURL(raw string) (string, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", errors.New("directory: invalid base URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("directory: invalid base URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("directory: base URL scheme must be http or https")
	}
	if u.Host == "" || u.Hostname() == "" || u.Opaque != "" {
		return "", errors.New("directory: base URL must include a host")
	}
	if u.User != nil {
		return "", errors.New("directory: base URL must not contain userinfo")
	}
	if u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "?") {
		return "", errors.New("directory: base URL must not contain a query string")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return "", errors.New("directory: base URL must not contain a fragment")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func isJSONContentType(header string) bool {
	mediaType := strings.TrimSpace(strings.Split(header, ";")[0])
	return strings.EqualFold(mediaType, "application/json")
}
