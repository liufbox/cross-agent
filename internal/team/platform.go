package team

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// UnknownReasonSpec describes a platform-specific UNKNOWN reason code, the
// routes and reporter roles allowed to emit it, and its mapped anomaly kind.
type UnknownReasonSpec struct {
	Code         string
	Routes       []string
	ReporterRule string // "target" or "sender_or_target"
	AnomalyKind  string
}

// PlatformSpec declares the static, read-only metadata for a supported
// AgentLink platform. Behavioral validators stay in package-private maps keyed
// by platform ID so callers cannot replace validation callbacks at runtime.
type PlatformSpec struct {
	ID                          string
	DisplayName                 string
	SameMachineNativeBypass     bool
	DefaultRoute                string
	DefaultCenterDeliveryMethod string
	AllowedDeliveryMethods      []string
	MeasuredDeliveryMethods     []string
	DeliveryMethodLeaseSeconds  map[string]int64
	UnknownReasons              []UnknownReasonSpec
}

var (
	platformIDPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	deliveryMethodPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

	builtinPlatformOrder = []string{"codex", "claude", "antigravity"}

	genericMailReasons = map[string]struct{}{
		"AGY_CALL_UNKNOWN":        {},
		"SERVICE_RESTART":         {},
		"TAKEOVER_LEASE_RELEASED": {},
		"ACK_TIMEOUT":             {},
		"CLAIM_TIMEOUT":           {},
		"SENDER_REPORTED_UNKNOWN": {},
		"CENTER_REPORTED_UNKNOWN": {},
		"MODEL_REFUSAL":           {},
		"RESPONSE_BLOCKED":        {},
		"SESSION_INTERRUPTED":     {},
		"AGENT_CRASHED":           {},
		"PROCESS_EXITED":          {},
		"CONTEXT_ERROR":           {},
		"QUOTA_EXHAUSTED":         {},
	}

	platformSpecs = map[string]PlatformSpec{
		"codex": {
			ID:                          "codex",
			DisplayName:                 "Codex",
			SameMachineNativeBypass:     true,
			DefaultRoute:                "center",
			DefaultCenterDeliveryMethod: "codex_queue",
			AllowedDeliveryMethods:      []string{"codex_thread", "codex_queue"},
			MeasuredDeliveryMethods:     []string{"codex_queue"},
			DeliveryMethodLeaseSeconds: map[string]int64{
				"codex_queue":  600,
				"codex_thread": 300,
			},
			UnknownReasons: []UnknownReasonSpec{
				{
					Code:         "CODEX_QUEUE_TIMEOUT",
					Routes:       []string{"native", "center"},
					ReporterRule: "sender_or_target",
					AnomalyKind:  "DELIVERY_TIMEOUT",
				},
				{
					Code:         "CODEX_QUEUE_FAILED",
					Routes:       []string{"native", "center"},
					ReporterRule: "sender_or_target",
					AnomalyKind:  "DELIVERY_FAILED",
				},
			},
		},
		"claude": {
			ID:                          "claude",
			DisplayName:                 "Claude",
			SameMachineNativeBypass:     true,
			DefaultRoute:                "center",
			DefaultCenterDeliveryMethod: "claude_channel",
			AllowedDeliveryMethods:      []string{"claude_send", "claude_channel"},
			MeasuredDeliveryMethods:     []string{"claude_channel"},
			DeliveryMethodLeaseSeconds: map[string]int64{
				"claude_channel": 600,
				"claude_send":    300,
			},
			UnknownReasons: []UnknownReasonSpec{
				{
					Code:         "CLAUDE_CHANNEL_FAILED",
					Routes:       []string{"center"},
					ReporterRule: "target",
					AnomalyKind:  "DELIVERY_FAILED",
				},
			},
		},
		"antigravity": {
			ID:                          "antigravity",
			DisplayName:                 "Antigravity",
			SameMachineNativeBypass:     true,
			DefaultRoute:                "agy_sidecar",
			DefaultCenterDeliveryMethod: "",
			AllowedDeliveryMethods:      []string{"agy_sidecar", "agy_pull"},
		},
	}

	platformNativeValidators = map[string]func(string) error{}

	platformPeerValidators = map[string]func(Request) (string, error){
		"antigravity": func(r Request) (string, error) {
			if !uuidNative.MatchString(r.Native) || r.Peer != "" {
				return "", errors.New("Antigravity requires a conversation UUID and no peer override")
			}
			return "", nil
		},
		"codex": func(r Request) (string, error) {
			return r.Native, nil
		},
		"claude": func(r Request) (string, error) {
			if r.Peer == "" {
				return "", nil
			}
			if !safeClaudePeer.MatchString(r.Peer) {
				return "", errors.New("invalid Claude peer name")
			}
			if strings.HasPrefix(strings.ToLower(r.Peer), "al-") && r.Peer != claudePeerForNative(r.Native) {
				return "", errors.New("peer does not match native identity")
			}
			return r.Peer, nil
		},
	}

	platformSameNativeFormatters = map[string]func(alias, peer, native string) string{
		"codex": func(targetLabel, peer, _ string) string {
			if peer != "" {
				return fmt.Sprintf("same-machine same-agent communication (codex -> %s) must use native Codex messaging (send_message_to_thread, threadId=%s) directly instead of agentlink team send", targetLabel, peer)
			}
			return fmt.Sprintf("same-machine same-agent communication (codex -> %s) must use native Codex messaging directly instead of agentlink team send", targetLabel)
		},
		"claude": func(targetLabel, peer, _ string) string {
			if peer != "" {
				return fmt.Sprintf("same-machine same-agent communication (claude -> %s) must use native Claude messaging (ListAgents / SendMessage, peer=%s) directly instead of agentlink team send", targetLabel, peer)
			}
			return fmt.Sprintf("same-machine same-agent communication (claude -> %s) must use native Claude messaging directly instead of agentlink team send", targetLabel)
		},
		"antigravity": func(targetLabel, _, native string) string {
			if native != "" {
				return fmt.Sprintf("same-machine same-agent communication (antigravity -> %s) must use native Antigravity messaging (send_message, conversation_id=%s) directly instead of agentlink team send", targetLabel, native)
			}
			return fmt.Sprintf("same-machine same-agent communication (antigravity -> %s) must use native Antigravity messaging directly instead of agentlink team send", targetLabel)
		},
	}
)

func init() {
	if err := validatePlatformSpecs(platformSpecs); err != nil {
		panic("invalid builtin platform specs: " + err.Error())
	}
}

func clonePlatformSpec(spec PlatformSpec) PlatformSpec {
	out := spec
	if spec.AllowedDeliveryMethods != nil {
		out.AllowedDeliveryMethods = append([]string(nil), spec.AllowedDeliveryMethods...)
	}
	if spec.MeasuredDeliveryMethods != nil {
		out.MeasuredDeliveryMethods = append([]string(nil), spec.MeasuredDeliveryMethods...)
	}
	if spec.DeliveryMethodLeaseSeconds != nil {
		out.DeliveryMethodLeaseSeconds = make(map[string]int64, len(spec.DeliveryMethodLeaseSeconds))
		for k, v := range spec.DeliveryMethodLeaseSeconds {
			out.DeliveryMethodLeaseSeconds[k] = v
		}
	}
	if spec.UnknownReasons != nil {
		out.UnknownReasons = make([]UnknownReasonSpec, len(spec.UnknownReasons))
		for i, r := range spec.UnknownReasons {
			rc := r
			if r.Routes != nil {
				rc.Routes = append([]string(nil), r.Routes...)
			}
			out.UnknownReasons[i] = rc
		}
	}
	return out
}

func validatePlatformSpecs(specs map[string]PlatformSpec) error {
	methodOwner := make(map[string]string)
	reasonOwner := make(map[string]string)
	for key, spec := range specs {
		id := strings.ToLower(strings.TrimSpace(spec.ID))
		if id == "" || spec.ID != id || id != key || !platformIDPattern.MatchString(id) {
			return fmt.Errorf("invalid platform ID %q (map key %q)", spec.ID, key)
		}
		if spec.DefaultRoute != "center" && spec.DefaultRoute != "agy_sidecar" {
			return fmt.Errorf("platform %q has unsupported default route %q", id, spec.DefaultRoute)
		}
		allowed := make(map[string]struct{}, len(spec.AllowedDeliveryMethods))
		for _, method := range spec.AllowedDeliveryMethods {
			if method == "" || !deliveryMethodPattern.MatchString(method) {
				return fmt.Errorf("platform %q has invalid delivery method %q", id, method)
			}
			if prev, exists := methodOwner[method]; exists {
				return fmt.Errorf("delivery method %q assigned to both %q and %q", method, prev, id)
			}
			methodOwner[method] = id
			allowed[method] = struct{}{}
		}
		if spec.DefaultRoute == "center" {
			if spec.DefaultCenterDeliveryMethod == "" {
				return fmt.Errorf("platform %q with default route center requires default_center_delivery_method", id)
			}
			if _, ok := allowed[spec.DefaultCenterDeliveryMethod]; !ok {
				return fmt.Errorf("platform %q default_center_delivery_method %q is not in allowed_delivery_methods", id, spec.DefaultCenterDeliveryMethod)
			}
		} else if spec.DefaultCenterDeliveryMethod != "" {
			if _, ok := allowed[spec.DefaultCenterDeliveryMethod]; !ok {
				return fmt.Errorf("platform %q default_center_delivery_method %q is not in allowed_delivery_methods", id, spec.DefaultCenterDeliveryMethod)
			}
		}
		for _, measured := range spec.MeasuredDeliveryMethods {
			if _, ok := allowed[measured]; !ok {
				return fmt.Errorf("platform %q measured delivery method %q is not in allowed_delivery_methods", id, measured)
			}
		}
		for method, lease := range spec.DeliveryMethodLeaseSeconds {
			if _, ok := allowed[method]; !ok {
				return fmt.Errorf("platform %q lease method %q is not in allowed_delivery_methods", id, method)
			}
			if lease <= 0 {
				return fmt.Errorf("platform %q lease for method %q must be positive", id, method)
			}
		}
		for _, reason := range spec.UnknownReasons {
			if reason.Code == "" {
				return fmt.Errorf("platform %q has empty unknown reason code", id)
			}
			if _, isGeneric := genericMailReasons[reason.Code]; isGeneric {
				return fmt.Errorf("platform %q unknown reason %q conflicts with generic reason", id, reason.Code)
			}
			if prev, exists := reasonOwner[reason.Code]; exists {
				return fmt.Errorf("unknown reason %q assigned to both %q and %q", reason.Code, prev, id)
			}
			if reason.ReporterRule != "target" && reason.ReporterRule != "sender_or_target" {
				return fmt.Errorf("platform %q unknown reason %q has invalid reporter rule %q", id, reason.Code, reason.ReporterRule)
			}
			if len(reason.Routes) == 0 {
				return fmt.Errorf("platform %q unknown reason %q must declare at least one route", id, reason.Code)
			}
			for _, rt := range reason.Routes {
				if rt != "native" && rt != "center" {
					return fmt.Errorf("platform %q unknown reason %q has invalid route %q", id, reason.Code, rt)
				}
			}
			reasonOwner[reason.Code] = id
		}
	}
	return nil
}

// IsKnownPlatform reports whether platform is registered in the static table.
func IsKnownPlatform(platform string) bool {
	_, ok := platformSpecs[strings.ToLower(strings.TrimSpace(platform))]
	return ok
}

// LookupPlatform returns a deep-copied PlatformSpec for the given platform ID.
func LookupPlatform(platform string) (PlatformSpec, bool) {
	spec, ok := platformSpecs[strings.ToLower(strings.TrimSpace(platform))]
	if !ok {
		return PlatformSpec{}, false
	}
	return clonePlatformSpec(spec), true
}

// RegisteredPlatformIDs returns all registered platform IDs with the builtin
// trio first and any extra test-registered platforms sorted lexicographically.
func RegisteredPlatformIDs() []string {
	out := make([]string, 0, len(platformSpecs))
	seen := make(map[string]struct{}, len(platformSpecs))
	for _, id := range builtinPlatformOrder {
		if _, ok := platformSpecs[id]; ok {
			out = append(out, id)
			seen[id] = struct{}{}
		}
	}
	var extras []string
	for id := range platformSpecs {
		if _, ok := seen[id]; !ok {
			extras = append(extras, id)
		}
	}
	sort.Strings(extras)
	out = append(out, extras...)
	return out
}

// AllAllowedDeliveryMethods returns a deterministic, deep-copied list of all
// delivery methods allowed across registered platforms.
func AllAllowedDeliveryMethods() []string {
	var out []string
	for _, id := range RegisteredPlatformIDs() {
		spec := platformSpecs[id]
		out = append(out, spec.AllowedDeliveryMethods...)
	}
	return out
}

// SafeMailDeliveryMethod returns method if it belongs to a registered platform,
// or an empty string otherwise.
func SafeMailDeliveryMethod(method string) string {
	for _, spec := range platformSpecs {
		for _, allowed := range spec.AllowedDeliveryMethods {
			if method == allowed {
				return method
			}
		}
	}
	return ""
}

// SafeMailReason returns reason if it is a known generic or registered
// platform-specific UNKNOWN reason code, otherwise "UNKNOWN".
func SafeMailReason(reason string) string {
	if _, ok := genericMailReasons[reason]; ok {
		return reason
	}
	for _, spec := range platformSpecs {
		for _, r := range spec.UnknownReasons {
			if reason == r.Code {
				return reason
			}
		}
	}
	return "UNKNOWN"
}

func validatePlatformNativeID(platform, native string) error {
	if fn, ok := platformNativeValidators[strings.ToLower(strings.TrimSpace(platform))]; ok && fn != nil {
		return fn(native)
	}
	return nil
}

func validatePlatformPeer(r Request) (string, error) {
	platform := strings.ToLower(strings.TrimSpace(r.Platform))
	if !IsKnownPlatform(platform) {
		return "", errors.New("unsupported platform")
	}
	if fn, ok := platformPeerValidators[platform]; ok && fn != nil {
		return fn(r)
	}
	if r.Peer != "" {
		return "", errors.New("peer override is not supported for this platform")
	}
	return r.Native, nil
}

func formatSamePlatformNativeError(platform, targetLabel, peer, native string) string {
	if fn, ok := platformSameNativeFormatters[strings.ToLower(strings.TrimSpace(platform))]; ok && fn != nil {
		return fn(targetLabel, peer, native)
	}
	return fmt.Sprintf("same-machine same-agent communication (%s -> %s) must use native messaging directly instead of agentlink team send", platform, targetLabel)
}

func isMeasuredCenterMethod(platform, method string) bool {
	spec, ok := platformSpecs[strings.ToLower(strings.TrimSpace(platform))]
	if !ok {
		return false
	}
	for _, m := range spec.MeasuredDeliveryMethods {
		if m == method {
			return true
		}
	}
	return false
}

func isMeasuredNativeMethod(platform, method string) bool {
	return strings.EqualFold(platform, "codex") && method == "codex_queue"
}

func lookupAttemptLeaseSeconds(deliveryMethod string) int64 {
	for _, spec := range platformSpecs {
		if lease, ok := spec.DeliveryMethodLeaseSeconds[deliveryMethod]; ok && lease > 0 {
			return lease
		}
	}
	return 300
}

func lookupPlatformUnknownReason(code string) (platformID string, spec UnknownReasonSpec, ok bool) {
	for id, ps := range platformSpecs {
		for _, r := range ps.UnknownReasons {
			if r.Code == code {
				return id, r, true
			}
		}
	}
	return "", UnknownReasonSpec{}, false
}

func routeAllowed(routes []string, route string) bool {
	for _, r := range routes {
		if r == route {
			return true
		}
	}
	return false
}
