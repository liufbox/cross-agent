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

const teamGroupUsage = `usage: agentlink team group <create|update|delete|disband|list|lead|assign> [flags]

Subcommands:
  create   --name "<名称>" [--id <group_id>] [--kind "<标签>"] [--scope "<职责边界>"] [--lead @alias] [--members @a,@b,@c]
  update   --id <group_id> [--name "<名称>"] [--kind "<标签>"] [--scope "<职责边界>"] [--clear]
  delete   --id <group_id>
  disband  --id <group_id>
  list
  lead     --id <group_id> (--target @alias | --clear)
  assign   --group <group_id|none> (--target @alias | --members @a,@b,@c) [--force-vacate] [--expected-lead-group <group_id>]`

const teamTierUsage = `usage: agentlink team tier --mode flat|two_tier [--cross-group via_lead|allow]`

func (c *command) teamGroup(ctx context.Context, args []string) error {
	if c.getenv == nil {
		c.getenv = func(string) string { return "" }
	}
	if len(args) == 0 || (len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help")) {
		_, err := io.WriteString(c.stdout, teamGroupUsage+"\n")
		return err
	}
	switch args[0] {
	case "create":
		return c.teamGroupCreate(ctx, args[1:])
	case "update":
		return c.teamGroupUpdate(ctx, args[1:])
	case "delete":
		return c.teamGroupDelete(ctx, args[1:])
	case "disband":
		return c.teamGroupDisband(ctx, args[1:])
	case "list":
		return c.teamGroupList(ctx, args[1:])
	case "lead":
		return c.teamGroupLead(ctx, args[1:])
	case "assign":
		return c.teamGroupAssign(ctx, args[1:])
	default:
		return fmt.Errorf("unknown team group subcommand %q\n%s", args[0], teamGroupUsage)
	}
}

func (c *command) teamGroupCreate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team group create", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	id := fs.String("id", "", "optional custom group_id (auto-generated when omitted)")
	name := fs.String("name", "", "display name (required)")
	kind := fs.String("kind", "", "optional display label")
	scope := fs.String("scope", "", "optional responsibility scope")
	lead := fs.String("lead", "", "optional lead @alias")
	members := fs.String("members", "", "optional comma-separated @alias list to merge into the group")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamGroupUsage)
	}
	if strings.TrimSpace(*name) == "" {
		return errors.New("team group create requires --name")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "group-create"
	req.GroupID = strings.TrimSpace(*id)
	req.GroupName = *name
	req.GroupKind = *kind
	req.GroupScope = *scope
	req.Target = strings.TrimSpace(*lead)
	req.MemberAliases = strings.TrimSpace(*members)
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamGroupUpdate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team group update", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	id := fs.String("id", "", "group_id (required)")
	name := fs.String("name", "", "new display name")
	kind := fs.String("kind", "", "new display label")
	scope := fs.String("scope", "", "new responsibility scope")
	clear := fs.Bool("clear", false, "allow clearing kind/scope when omitted or empty")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamGroupUsage)
	}
	if strings.TrimSpace(*id) == "" {
		return errors.New("team group update requires --id")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "group-update"
	req.GroupID = strings.TrimSpace(*id)
	req.GroupName = *name
	req.GroupKind = *kind
	req.GroupScope = *scope
	req.Clear = *clear
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamGroupDelete(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team group delete", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	id := fs.String("id", "", "group_id (required, must be empty)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || strings.TrimSpace(*id) == "" {
		return errors.New("team group delete requires --id <group_id>")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "group-delete"
	req.GroupID = strings.TrimSpace(*id)
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamGroupDisband(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team group disband", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	id := fs.String("id", "", "group_id (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || strings.TrimSpace(*id) == "" {
		return errors.New("team group disband requires --id <group_id>")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "group-disband"
	req.GroupID = strings.TrimSpace(*id)
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamGroupList(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team group list", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamGroupUsage)
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "group-list"
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamGroupLead(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team group lead", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	id := fs.String("id", "", "group_id (required)")
	target := fs.String("target", "", "lead @alias")
	clear := fs.Bool("clear", false, "vacate current lead")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamGroupUsage)
	}
	if strings.TrimSpace(*id) == "" {
		return errors.New("team group lead requires --id <group_id>")
	}
	if (*clear && strings.TrimSpace(*target) != "") || (!*clear && strings.TrimSpace(*target) == "") {
		return errors.New("team group lead requires exactly one of --target @alias or --clear")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "group-lead"
	req.GroupID = strings.TrimSpace(*id)
	req.Target = strings.TrimSpace(*target)
	req.Clear = *clear
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamGroupAssign(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team group assign", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	group := fs.String("group", "", "target group_id or none (required)")
	target := fs.String("target", "", "single member @alias")
	members := fs.String("members", "", "comma-separated member @aliases")
	forceVacate := fs.Bool("force-vacate", false, "vacate current group lead role before moving")
	expectedLeadGroup := fs.String("expected-lead-group", "", "optional CAS check for force-vacate")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamGroupUsage)
	}
	if strings.TrimSpace(*group) == "" {
		return errors.New("team group assign requires --group <group_id|none>")
	}
	if (strings.TrimSpace(*target) != "") == (strings.TrimSpace(*members) != "") {
		return errors.New("team group assign requires exactly one of --target @alias or --members @a,@b")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "group-assign"
	req.GroupID = strings.TrimSpace(*group)
	req.Target = strings.TrimSpace(*target)
	req.MemberAliases = strings.TrimSpace(*members)
	req.ForceVacateLead = *forceVacate
	req.ExpectedLeadGroupID = strings.TrimSpace(*expectedLeadGroup)
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamTier(ctx context.Context, args []string) error {
	if c.getenv == nil {
		c.getenv = func(string) string { return "" }
	}
	if len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		_, err := io.WriteString(c.stdout, teamTierUsage+"\n")
		return err
	}
	fs := flag.NewFlagSet("team tier", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	mode := fs.String("mode", "", "tier mode: flat|two_tier (required)")
	cross := fs.String("cross-group", "", "cross-group policy: via_lead|allow")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || strings.TrimSpace(*mode) == "" {
		return errors.New(teamTierUsage)
	}
	m := strings.ToLower(strings.TrimSpace(*mode))
	if m != "flat" && m != "two_tier" {
		return errors.New(teamTierUsage)
	}
	cp := strings.ToLower(strings.TrimSpace(*cross))
	if cp != "" && cp != "via_lead" && cp != "allow" {
		return errors.New(teamTierUsage)
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = "project-tier"
	req.TierMode = m
	req.CrossGroupPolicy = cp
	return c.teamCallPrint(ctx, req)
}

// Compile-time check that team.Request stays Go-comparable.
var _ = func(a, b team.Request) bool { return a == b }
