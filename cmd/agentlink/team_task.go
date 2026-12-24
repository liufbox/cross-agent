package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"agentlink/internal/team"
)

const teamTaskUsage = `usage: agentlink team task <create|update|accept|list|show|tracker> [flags]

Subcommands:
  create   --title "..." [--id T-001] [--group <group_id|none>] [--owner @alias] [--reviewer @alias] [--deps T-001,T-002] [--spec-ref "..."] [--summary "..."]
  update   --id T-001 [--version N] [--title "..."] [--group <group_id|none>] [--state TODO|IN_PROGRESS|BLOCKED|IN_REVIEW|CANCELLED] [--owner @alias|""] [--reviewer @alias|""] [--deps T-001|""] [--spec-ref "..."] [--summary "..."] [--note "..."]
  accept   --id T-001 (--pass | --reject) [--note "..."] [--version N]
  list     [--group <group_id|none>] [--state TODO|IN_PROGRESS|BLOCKED|IN_REVIEW|DONE|CANCELLED] [--owner @alias|unassigned] [--ready]
  show     --id T-001
  tracker  --target @alias (--on | --off)`

func (c *command) teamTask(ctx context.Context, args []string) error {
	if c.getenv == nil {
		c.getenv = func(string) string { return "" }
	}
	if len(args) == 0 || (len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help")) {
		_, err := io.WriteString(c.stdout, teamTaskUsage+"\n")
		return err
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "create":
		return c.teamTaskCreate(ctx, rest)
	case "update":
		return c.teamTaskUpdate(ctx, rest)
	case "accept":
		return c.teamTaskAccept(ctx, rest)
	case "list":
		return c.teamTaskList(ctx, rest)
	case "show":
		return c.teamTaskShow(ctx, rest)
	case "tracker":
		return c.teamTaskTracker(ctx, rest)
	default:
		return fmt.Errorf("unknown team task subcommand %q\n%s", sub, teamTaskUsage)
	}
}

func (c *command) teamTaskCreate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team task create", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	id := fs.String("id", "", "optional custom task ID (default auto T-001, T-002...)")
	group := fs.String("group", "", "optional tier-2 group_id (or none for top-level)")
	title := fs.String("title", "", "task title (required)")
	owner := fs.String("owner", "", "optional owner @alias")
	reviewer := fs.String("reviewer", "", "optional independent reviewer @alias")
	deps := fs.String("deps", "", "optional comma-separated dependency task IDs")
	specRef := fs.String("spec-ref", "", "optional specification or file reference")
	summary := fs.String("summary", "", "optional progress summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamTaskUsage)
	}
	if strings.TrimSpace(*title) == "" {
		return errors.New("team task create requires --title")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "task-create"
	req.Task = &team.TaskRequest{
		ID:       strings.TrimSpace(*id),
		GroupID:  strings.TrimSpace(*group),
		Title:    *title,
		Owner:    strings.TrimSpace(*owner),
		Reviewer: strings.TrimSpace(*reviewer),
		Deps:     *deps,
		SpecRef:  *specRef,
		Summary:  *summary,
	}
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamTaskUpdate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team task update", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	id := fs.String("id", "", "task ID (required)")
	version := fs.Int64("version", 0, "optional expected version for CAS")
	group := fs.String("group", "", "tier-2 group_id (or none/empty string to move to top-level)")
	title := fs.String("title", "", "new task title")
	state := fs.String("state", "", "new state: TODO|IN_PROGRESS|BLOCKED|IN_REVIEW|CANCELLED")
	owner := fs.String("owner", "", "new owner @alias (empty string clears)")
	reviewer := fs.String("reviewer", "", "new reviewer @alias (empty string clears)")
	deps := fs.String("deps", "", "comma-separated dependency task IDs (empty string clears)")
	specRef := fs.String("spec-ref", "", "specification or file reference")
	summary := fs.String("summary", "", "progress summary")
	note := fs.String("note", "", "short audit note")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamTaskUsage)
	}
	if strings.TrimSpace(*id) == "" {
		return errors.New("team task update requires --id")
	}
	if *version < 0 {
		return errors.New("team task update --version must be positive")
	}
	tr := &team.TaskRequest{
		ID:      strings.TrimSpace(*id),
		Version: *version,
		Note:    team.SanitizeAuditNote(*note),
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "group":
			tr.GroupID, tr.GroupIDSet = strings.TrimSpace(*group), true
		case "title":
			tr.Title, tr.TitleSet = *title, true
		case "state":
			tr.State, tr.StateSet = *state, true
		case "owner":
			tr.Owner, tr.OwnerSet = *owner, true
		case "reviewer":
			tr.Reviewer, tr.ReviewerSet = *reviewer, true
		case "deps":
			tr.Deps, tr.DepsSet = *deps, true
		case "spec-ref":
			tr.SpecRef, tr.SpecRefSet = *specRef, true
		case "summary":
			tr.Summary, tr.SummarySet = *summary, true
		}
	})
	if !tr.TitleSet && !tr.StateSet && !tr.OwnerSet && !tr.ReviewerSet && !tr.DepsSet && !tr.SpecRefSet && !tr.SummarySet && !tr.GroupIDSet {
		return errors.New("team task update requires at least one field flag (--title, --group, --state, --owner, --reviewer, --deps, --spec-ref, or --summary)")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "task-update"
	req.Task = tr
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamTaskAccept(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team task accept", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	id := fs.String("id", "", "task ID (required)")
	pass := fs.Bool("pass", false, "mark task DONE after independent review")
	reject := fs.Bool("reject", false, "return task to IN_PROGRESS after review")
	note := fs.String("note", "", "optional acceptance note")
	version := fs.Int64("version", 0, "optional expected version for CAS")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamTaskUsage)
	}
	if strings.TrimSpace(*id) == "" {
		return errors.New("team task accept requires --id")
	}
	if *pass == *reject {
		return errors.New("team task accept requires exactly one of --pass or --reject")
	}
	if *version < 0 {
		return errors.New("team task accept --version must be positive")
	}
	decision := "pass"
	if *reject {
		decision = "reject"
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "task-accept"
	req.Task = &team.TaskRequest{
		ID:       strings.TrimSpace(*id),
		Decision: decision,
		Note:     team.SanitizeAuditNote(*note),
		Version:  *version,
	}
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamTaskList(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team task list", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	group := fs.String("group", "", "filter by tier-2 group_id or none")
	state := fs.String("state", "", "filter by state: TODO|IN_PROGRESS|BLOCKED|IN_REVIEW|DONE|CANCELLED")
	owner := fs.String("owner", "", "filter by owner @alias, @master, or unassigned")
	ready := fs.Bool("ready", false, "show only TODO tasks whose dependencies are all DONE")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamTaskUsage)
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "task-list"
	req.Task = &team.TaskRequest{
		GroupID:   strings.TrimSpace(*group),
		State:     strings.TrimSpace(*state),
		Owner:     strings.TrimSpace(*owner),
		ReadyOnly: *ready,
	}
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamTaskShow(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team task show", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	id := fs.String("id", "", "task ID (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamTaskUsage)
	}
	if strings.TrimSpace(*id) == "" {
		return errors.New("team task show requires --id")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "task-show"
	req.Task = &team.TaskRequest{ID: strings.TrimSpace(*id)}
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamTaskTracker(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team task tracker", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	target := fs.String("target", "", "target member @alias (required, not @master)")
	on := fs.Bool("on", false, "grant task tracker permission")
	off := fs.Bool("off", false, "revoke task tracker permission")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamTaskUsage)
	}
	if strings.TrimSpace(*target) == "" {
		return errors.New("team task tracker requires --target @alias")
	}
	if *on == *off {
		return errors.New("team task tracker requires exactly one of --on or --off")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "task-tracker"
	req.Target = strings.TrimSpace(*target)
	req.Task = &team.TaskRequest{Enabled: *on}
	return c.teamCallPrint(ctx, req)
}
