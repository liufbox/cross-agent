package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlink/internal/team"
)

var (
	teamChannelAliasPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	teamChannelCursorPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
)

func teamChannelAllowedMsgType(msgType string) bool {
	switch msgType {
	case "task", "update", "review", "notification", "handoff", "question", "reply":
		return true
	default:
		return false
	}
}

func teamChannelMCPTools() []map[string]any {
	return []map[string]any{
		{
			"name":        "inbox",
			"description": "Read-only lookup of incoming AgentLink cross-Agent messages for the current Claude session. Pass id to read one message body and recipient_checked metadata, or omit id to list pending messages with optional cursor/limit.",
			"annotations": map[string]any{
				"readOnlyHint":    true,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "Exact message UUID to fetch.",
					},
					"cursor": map[string]any{
						"type":        "string",
						"description": "Nonnegative sequence cursor for listing (cannot be combined with id).",
					},
					"limit": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     16,
						"description": "Maximum number of messages to return when listing (1-16, cannot be combined with id).",
					},
				},
			},
		},
		{
			"name":        "recover_list",
			"description": "Read-only list of unsettled incoming AgentLink message metadata for the current Claude session. Never modifies state or marks messages read/acknowledged.",
			"annotations": map[string]any{
				"readOnlyHint":    true,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"state": map[string]any{
						"type":        "string",
						"enum":        []string{"UNKNOWN"},
						"description": "Optional filter; only UNKNOWN is supported.",
					},
					"cursor": map[string]any{
						"type":        "string",
						"description": "Nonnegative sequence cursor (default \"0\").",
					},
					"limit": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     16,
						"description": "Maximum number of entries to return (default 8, range 1-16).",
					},
				},
			},
		},
		{
			"name":        "ack",
			"description": "Acknowledge receipt of an incoming AgentLink message addressed to this Claude session. ACK records receipt only; start new work only when disposition is \"first\".",
			"annotations": map[string]any{
				"readOnlyHint":    false,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "Exact message UUID to acknowledge.",
					},
				},
			},
		},
		{
			"name":        "consume",
			"description": "Mark an incoming AgentLink message for this Claude session as consumed after the work is completed or reliably saved. Clears the central copy of the body.",
			"annotations": map[string]any{
				"readOnlyHint":    false,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "Exact message UUID to consume.",
					},
				},
			},
		},
	}
}

type teamChannelToolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

func (c *command) writeTeamChannelRPCError(cancel context.CancelFunc, writeMu *sync.Mutex, id json.RawMessage, code int, message string) {
	writeMu.Lock()
	err := writeTeamRPC(c.stdout, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
	writeMu.Unlock()
	if err != nil {
		cancel()
	}
}

func (c *command) writeTeamChannelToolResult(cancel context.CancelFunc, writeMu *sync.Mutex, id json.RawMessage, text string, isError bool) {
	writeMu.Lock()
	err := writeTeamRPC(c.stdout, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"content": []map[string]string{
				{
					"type": "text",
					"text": text,
				},
			},
			"isError": isError,
		},
	})
	writeMu.Unlock()
	if err != nil {
		cancel()
	}
}

func (c *command) handleTeamChannelToolCall(ctx context.Context, cancel context.CancelFunc, home, session string, req teamChannelRPC, writeMu *sync.Mutex) {
	var params teamChannelToolCallParams
	if len(req.Params) == 0 || json.Unmarshal(req.Params, &params) != nil || strings.TrimSpace(params.Name) == "" {
		c.writeTeamChannelRPCError(cancel, writeMu, req.ID, -32602, "invalid tools/call params")
		return
	}
	switch params.Name {
	case "inbox", "recover_list", "ack", "consume":
	default:
		c.writeTeamChannelRPCError(cancel, writeMu, req.ID, -32602, fmt.Sprintf("unknown tool: %s", params.Name))
		return
	}

	rawArgs := bytes.TrimSpace(params.Arguments)
	if len(rawArgs) == 0 {
		rawArgs = []byte("{}")
	}

	callCtx, callCancel := context.WithTimeout(ctx, 15*time.Second)
	defer callCancel()

	identity, err := teamIdentity(home, "claude", session)
	if err != nil {
		c.writeTeamChannelToolResult(cancel, writeMu, req.ID, "AgentLink session identity is unavailable for this Claude session; verify with `team whoami`.", true)
		return
	}

	var out string
	switch params.Name {
	case "inbox":
		out, err = runTeamChannelInboxTool(callCtx, home, identity, rawArgs)
	case "recover_list":
		out, err = runTeamChannelRecoverListTool(callCtx, home, identity, rawArgs)
	case "ack":
		out, err = runTeamChannelAckTool(callCtx, home, identity, rawArgs)
	case "consume":
		out, err = runTeamChannelConsumeTool(callCtx, home, identity, rawArgs)
	}
	if err != nil {
		c.writeTeamChannelToolResult(cancel, writeMu, req.ID, err.Error(), true)
		return
	}
	c.writeTeamChannelToolResult(cancel, writeMu, req.ID, out, false)
}

func decodeStrictToolArgs(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid tool arguments: %w", err)
	}
	return nil
}

func marshalToolJSON(v any) (string, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func runTeamChannelInboxTool(ctx context.Context, home string, identity team.Request, rawArgs []byte) (string, error) {
	var args struct {
		ID     string `json:"id"`
		Cursor string `json:"cursor"`
		Limit  *int   `json:"limit"`
	}
	if err := decodeStrictToolArgs(rawArgs, &args); err != nil {
		return "", err
	}
	id := strings.ToLower(strings.TrimSpace(args.ID))
	cursor := strings.TrimSpace(args.Cursor)
	if id != "" {
		if !teamRefPattern.MatchString(id) {
			return "", errors.New("inbox id must be a valid message UUID")
		}
		if cursor != "" || args.Limit != nil {
			return "", errors.New("inbox id cannot be combined with cursor or limit")
		}
	}
	if cursor != "" {
		if !teamChannelCursorPattern.MatchString(cursor) {
			return "", errors.New("inbox cursor must be a nonnegative integer string")
		}
		if _, err := strconv.ParseInt(cursor, 10, 64); err != nil {
			return "", errors.New("inbox cursor must fit a nonnegative 64-bit integer")
		}
	}
	limit := 0
	if args.Limit != nil {
		if *args.Limit < 1 || *args.Limit > 16 {
			return "", errors.New("inbox limit must be between 1 and 16")
		}
		limit = *args.Limit
	}
	req := identity
	req.Op = "inbox"
	req.ID = id
	req.Cursor = cursor
	req.Limit = limit
	response, err := teamCallCLI(ctx, home, req)
	if err != nil {
		return "", err
	}
	response.Challenge, response.Peer = "", ""
	sanitizeTeamUnknownSummary(&response)
	pending := strings.EqualFold(response.State, "PENDING") || strings.EqualFold(response.Self.State, "PENDING")
	if !pending && response.MasterHint == "" {
		response.MasterHint = teamMasterHint(response)
	}
	if pending {
		response.RoleHint = pendingRoleHint("claude", false)
	} else if response.RoleHint == "" && roleHintOperation("inbox") {
		response.RoleHint = teamRoleSyncHint(response)
	}
	return marshalToolJSON(response)
}

func runTeamChannelRecoverListTool(ctx context.Context, home string, identity team.Request, rawArgs []byte) (string, error) {
	var args struct {
		State  string `json:"state"`
		Cursor string `json:"cursor"`
		Limit  *int   `json:"limit"`
	}
	if err := decodeStrictToolArgs(rawArgs, &args); err != nil {
		return "", err
	}
	state := strings.TrimSpace(args.State)
	if state != "" && state != "UNKNOWN" {
		return "", errors.New("recover_list state supports only UNKNOWN")
	}
	cursor := strings.TrimSpace(args.Cursor)
	if cursor == "" {
		cursor = "0"
	} else {
		if !teamChannelCursorPattern.MatchString(cursor) {
			return "", errors.New("recover_list cursor must be a nonnegative integer string")
		}
		if _, err := strconv.ParseInt(cursor, 10, 64); err != nil {
			return "", errors.New("recover_list cursor must fit a nonnegative 64-bit integer")
		}
	}
	limit := 8
	if args.Limit != nil {
		if *args.Limit < 1 || *args.Limit > 16 {
			return "", errors.New("recover_list limit must be between 1 and 16")
		}
		limit = *args.Limit
	}
	req := identity
	req.Op = "recover"
	req.State = state
	req.Cursor = cursor
	req.Limit = limit
	response, err := teamCallCLI(ctx, home, req)
	if err != nil {
		return "", err
	}
	if !uuidPattern.MatchString(response.Project) {
		return "", errors.New("recover_list returned an invalid project")
	}
	if state == "UNKNOWN" {
		for _, m := range response.Messages {
			if m.State != "UNKNOWN" {
				return "", errors.New("unexpected recovery filter result")
			}
		}
	}
	var buf bytes.Buffer
	if err := printTeamRecovery(&buf, response); err != nil {
		return "", err
	}
	return strings.TrimSpace(buf.String()), nil
}

func runTeamChannelAckTool(ctx context.Context, home string, identity team.Request, rawArgs []byte) (string, error) {
	var args struct {
		ID string `json:"id"`
	}
	if err := decodeStrictToolArgs(rawArgs, &args); err != nil {
		return "", err
	}
	id := strings.ToLower(strings.TrimSpace(args.ID))
	if !teamRefPattern.MatchString(id) {
		return "", errors.New("ack requires a valid message UUID id")
	}
	req := identity
	req.Op = "ack"
	req.ID = id
	wd, wt, br := detectLocalGitContext("")
	req.WorkingDir, req.Worktree, req.GitBranch = wd, wt, br
	response, err := teamCallCLI(ctx, home, req)
	if err != nil {
		return "", err
	}
	response.Challenge, response.Peer = "", ""
	sanitizeTeamUnknownSummary(&response)
	if response.ID != req.ID {
		return "", errors.New("ack returned a mismatched message ID; stop and check status before continuing")
	}
	valid := response.Disposition == "first" && response.State == "ACKED" ||
		response.Disposition == "already_acked" && response.State == "ACKED" ||
		response.Disposition == "consumed" && response.State == "CONSUMED" ||
		response.Disposition == "closed" && response.State == "CLOSED_UNKNOWN"
	if !valid {
		return "", errors.New("ack returned a missing or invalid disposition/state; stop and check status and the saved work record before continuing")
	}
	if !strings.EqualFold(response.State, "PENDING") && !strings.EqualFold(response.Self.State, "PENDING") && response.MasterHint == "" {
		response.MasterHint = teamMasterHint(response)
	}
	guidance := teamAckGuidance(response.Disposition)
	if response.Disposition == "first" || response.Disposition == "already_acked" {
		guidance += " You may call mcp__agentlink__consume(id=\"" + id + "\") once the work is finished or reliably saved."
	}
	if response.Disposition == "already_acked" && response.WorkStage != "" {
		guidance += fmt.Sprintf(" Saved work_stage=%s.", response.WorkStage)
		if response.AnomalyKind != "" {
			guidance += fmt.Sprintf(" Last anomaly_kind=%s.", response.AnomalyKind)
		}
		if response.WorkStage == "BLOCKED" || response.WorkStage == "NEEDS_VERIFICATION" || response.WorkStage == "INTERRUPTED" || response.WorkStage == "ESCALATED" {
			guidance += " Resolve and update checkpoint to SAVED before consuming."
		}
	}
	if response.UnknownCount > 0 && response.LatestUnknownID != "" {
		guidance += fmt.Sprintf(" Note: you also have %d unrecovered UNKNOWN incoming message(s) (latest %s); inspect with mcp__agentlink__recover_list(state=\"UNKNOWN\") or mcp__agentlink__inbox(id=\"%s\") without asking the sender to resend.", response.UnknownCount, response.LatestUnknownID, response.LatestUnknownID)
	}
	if response.AwaitingConsumption >= 5 {
		guidance += fmt.Sprintf(" Note: you currently have %d ACKED message(s) awaiting consumption; inspect with mcp__agentlink__recover_list() and call mcp__agentlink__consume(id=\"<ID>\") for items already completed or reliably saved.", response.AwaitingConsumption)
	}
	return marshalToolJSON(struct {
		team.Response
		AckGuidance string `json:"ack_guidance"`
	}{Response: response, AckGuidance: guidance})
}

func runTeamChannelConsumeTool(ctx context.Context, home string, identity team.Request, rawArgs []byte) (string, error) {
	var args struct {
		ID string `json:"id"`
	}
	if err := decodeStrictToolArgs(rawArgs, &args); err != nil {
		return "", err
	}
	id := strings.ToLower(strings.TrimSpace(args.ID))
	if !teamRefPattern.MatchString(id) {
		return "", errors.New("consume requires a valid message UUID id")
	}
	req := identity
	req.Op = "consume"
	req.ID = id
	response, err := teamCallCLI(ctx, home, req)
	if err != nil {
		return "", err
	}
	response.Challenge, response.Peer = "", ""
	sanitizeTeamUnknownSummary(&response)
	if !strings.EqualFold(response.State, "PENDING") && !strings.EqualFold(response.Self.State, "PENDING") && response.MasterHint == "" {
		response.MasterHint = teamMasterHint(response)
	}
	return marshalToolJSON(response)
}
