package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type agyHookInput struct {
	HookEventName  string `json:"hookEventName"`
	ConversationID string `json:"conversationId"`
	ModelName      string `json:"modelName"`
	ToolCall       struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Args struct {
			CommandLine string `json:"CommandLine"`
		} `json:"args"`
	} `json:"toolCall"`
}

type agyHookDecision struct {
	Decision  string            `json:"decision"`
	Overwrite map[string]string `json:"overwrite,omitempty"`
}

func (c *command) agyHook(ctx context.Context, args []string) error {
	fs := flagSet("agy-hook", c.stderr)
	adapterPath := fs.String("adapter-file", "", "Antigravity adapter credential file")
	addr := fs.String("addr", c.defaultAddr(), "broker loopback address")
	exe := fs.String("exe", "", "absolute path of this agentlink executable")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *adapterPath == "" || *exe == "" {
		return errors.New("agy-hook requires --adapter-file and absolute --exe")
	}
	if err := validateListenAddr(*addr); err != nil {
		return err
	}
	if !filepath.IsAbs(*exe) {
		return errors.New("--exe must be an absolute path")
	}
	c.baseURL = "http://" + *addr
	var adapter adapterFile
	if err := readJSONFile(*adapterPath, &adapter); err != nil {
		return fmt.Errorf("read adapter file: %w", err)
	}
	if adapter.Token == "" || adapter.Platform != "antigravity" {
		return errors.New("adapter file must contain an Antigravity adapter token")
	}
	var input agyHookInput
	decodeErr := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&input)
	if decodeErr != nil {
		return writeHookDecision(c.stdout, agyHookDecision{Decision: "deny"})
	}
	decision := c.issueAGYDecision(ctx, input, *exe, *addr, adapter)
	return writeHookDecision(c.stdout, decision)
}

func (c *command) issueAGYDecision(ctx context.Context, input agyHookInput, exe, addr string, adapter adapterFile) agyHookDecision {
	decision, shouldTicket, err := c.prepareAGYCommand(input, exe)
	if err != nil {
		return agyHookDecision{Decision: "deny"}
	}
	if !shouldTicket {
		return decision
	}
	words, _ := splitSimpleCommand(input.ToolCall.Args.CommandLine)
	if hasMismatchedBrokerAddr(words[2:], addr) {
		return agyHookDecision{Decision: "deny"}
	}
	response, err := c.post(ctx, "ticket", adapter.Token, map[string]string{
		"native_id": input.ConversationID,
		"op":        words[1],
		"call_id":   input.ToolCall.ID,
		"model":     input.ModelName,
	})
	if err != nil {
		return agyHookDecision{Decision: "deny"}
	}
	var ticketResponse struct {
		Ticket string `json:"ticket"`
	}
	if json.Unmarshal(response, &ticketResponse) != nil || ticketResponse.Ticket == "" || !isSafeTicket(ticketResponse.Ticket) {
		return agyHookDecision{Decision: "deny"}
	}
	decision.Overwrite["CommandLine"] += " --ticket " + ticketResponse.Ticket
	return decision
}

func (c *command) prepareAGYCommand(input agyHookInput, exe string) (agyHookDecision, bool, error) {
	allow := agyHookDecision{Decision: "allow"}
	if input.HookEventName != "PreToolUse" || input.ToolCall.Name != "run_command" {
		return allow, false, nil
	}
	line := input.ToolCall.Args.CommandLine
	if line == "" {
		return allow, false, nil
	}
	if strings.ContainsAny(line, "\r\n") {
		if hasExecutablePrefix(line, exe) && containsHookCommand(line) {
			return allow, true, errors.New("multi-line agentlink command")
		}
		return allow, false, nil
	}
	words, err := splitSimpleCommand(line)
	if err != nil {
		if hasExecutablePrefix(line, exe) && containsHookCommand(line) {
			return allow, true, errors.New("malformed agentlink command")
		}
		return allow, false, nil
	}
	if len(words) == 0 {
		return allow, false, nil
	}
	if !sameExecutable(words[0], exe) {
		return allow, false, nil
	}
	if len(words) < 2 || !hookAllowedCommand(words[1]) {
		return allow, false, nil
	}
	if strings.ContainsAny(line, ";&|<>$`(){}[]*?!") || hasTicketFlag(words[2:]) {
		return allow, true, errors.New("unsafe or already ticketed probe command")
	}
	if input.ConversationID == "" || input.ModelName == "" || input.ToolCall.ID == "" {
		return allow, true, errors.New("missing hook identity")
	}
	return agyHookDecision{Decision: "allow", Overwrite: map[string]string{"CommandLine": line}}, true, nil
}

func hasExecutablePrefix(line, exe string) bool {
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) < len(exe) || !strings.EqualFold(trimmed[:len(exe)], exe) {
		return false
	}
	return len(trimmed) == len(exe) || trimmed[len(exe)] == ' ' || trimmed[len(exe)] == '\t'
}

func containsHookCommand(line string) bool {
	for _, op := range []string{"join", "ack", "status", "send", "ask", "report", "reply", "accept"} {
		if strings.Contains(strings.ToLower(line), " "+op+" ") || strings.HasSuffix(strings.ToLower(line), " "+op) {
			return true
		}
	}
	return false
}

func hookAllowedCommand(op string) bool {
	switch op {
	case "join", "ack", "status", "send", "ask", "report", "reply", "accept":
		return true
	default:
		return false
	}
}

func hasTicketFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--ticket" || strings.HasPrefix(arg, "--ticket=") {
			return true
		}
	}
	return false
}

func hasMismatchedBrokerAddr(args []string, expected string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "--addr=") {
			return strings.TrimPrefix(arg, "--addr=") != expected
		}
		if arg == "--addr" {
			if i+1 >= len(args) || args[i+1] != expected {
				return true
			}
			i++
		}
	}
	return false
}

func sameExecutable(got, expected string) bool {
	if !filepath.IsAbs(got) || !filepath.IsAbs(expected) {
		return false
	}
	return strings.EqualFold(filepath.Clean(got), filepath.Clean(expected))
}

// splitSimpleCommand permits plain arguments and quotes without interpreting shell syntax.
func splitSimpleCommand(line string) ([]string, error) {
	var words []string
	var b strings.Builder
	var quote rune
	inWord := false
	for _, r := range line {
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				b.WriteRune(r)
			}
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
			inWord = true
		case ' ', '\t':
			if inWord {
				words = append(words, b.String())
				b.Reset()
				inWord = false
			}
		default:
			b.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote")
	}
	if inWord {
		words = append(words, b.String())
	}
	return words, nil
}

func isSafeTicket(ticket string) bool {
	if ticket == "" {
		return false
	}
	for _, r := range ticket {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func writeHookDecision(out io.Writer, decision agyHookDecision) error {
	return json.NewEncoder(out).Encode(decision)
}
