package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

type binding struct {
	Platform string `json:"platform"`
	State    string `json:"state"`
}

type message struct {
	Acked  bool   `json:"acked"`
	Result string `json:"result"`
}

type summary struct {
	Members        int  `json:"members"`
	Codex          int  `json:"codex"`
	Claude         int  `json:"claude"`
	Controllers    int  `json:"controllers"`
	PendingMembers int  `json:"pending_members"`
	Messages       int  `json:"messages"`
	Acked          int  `json:"acked"`
	Unacked        int  `json:"unacked"`
	Unknown        int  `json:"unknown"`
	OK             bool `json:"ok"`
}

const usage = `Usage: labcheck [-h|--help]

Read one inspect JSON object from stdin with bindings and messages arrays.
Output: members, codex, claude, controllers, pending_members, messages,
acked, unacked, unknown, and ok. ok is true with exactly one controller,
no pending members, and no unacked messages.
`

func run(r io.Reader, w io.Writer) error {
	dec := json.NewDecoder(r)
	var input map[string]json.RawMessage
	if err := dec.Decode(&input); err != nil {
		return fmt.Errorf("decode input: %w", err)
	}
	if input == nil {
		return errors.New("input must be an object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return fmt.Errorf("decode trailing input: %w", err)
	}

	bindingsRaw, ok := input["bindings"]
	if !ok {
		return errors.New("missing bindings")
	}
	messagesRaw, ok := input["messages"]
	if !ok {
		return errors.New("missing messages")
	}
	var bindings []binding
	if err := json.Unmarshal(bindingsRaw, &bindings); err != nil || bindingsRaw[0] != '[' {
		return errors.New("bindings must be an array")
	}
	var messages []message
	if err := json.Unmarshal(messagesRaw, &messages); err != nil || messagesRaw[0] != '[' {
		return errors.New("messages must be an array")
	}

	result := summary{
		Members:  len(bindings),
		Messages: len(messages),
	}
	for _, b := range bindings {
		switch b.Platform {
		case "codex":
			result.Codex++
		case "claude":
			result.Claude++
		}
		if b.State == "MAIN" {
			result.Controllers++
		}
		if b.State == "PENDING" {
			result.PendingMembers++
		}
	}
	for _, m := range messages {
		if m.Acked {
			result.Acked++
		} else {
			result.Unacked++
			if m.Result == "UNKNOWN" {
				result.Unknown++
			}
		}
	}
	result.OK = result.Controllers == 1 && result.PendingMembers == 0 && result.Unacked == 0

	encoded, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode result: %w", err)
	}
	encoded = append(encoded, '\n')
	_, err = w.Write(encoded)
	return err
}

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runCLI(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) > 0 {
		if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
			_, _ = io.WriteString(out, usage)
			return 0
		}
		_, _ = io.WriteString(errOut, "unknown argument\n")
		return 1
	}
	if err := run(in, out); err != nil {
		_, _ = io.WriteString(errOut, "invalid input\n")
		return 1
	}
	return 0
}
