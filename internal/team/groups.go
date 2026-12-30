package team

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxGroupNameRunes  = 64
	maxGroupKindRunes  = 32
	maxGroupScopeRunes = 256
)

var (
	groupIDPattern       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	groupSlugNonASCII    = regexp.MustCompile(`[^a-z0-9._-]+`)
	groupSlugMultiDash   = regexp.MustCompile(`-+`)
	reservedGroupIDNames = map[string]bool{
		"master":     true,
		"all":        true,
		"none":       true,
		"unassigned": true,
		"direct":     true,
	}
)

// GroupError carries a stable public error code and optional group label for
// HTTP/CLI propagation without losing actionable Chinese group names.
type GroupError struct {
	Code    string
	GroupID string
	Name    string
	Msg     string
}

func (e *GroupError) Error() string {
	if e == nil {
		return ""
	}
	if e.Msg != "" {
		return e.Msg
	}
	return e.Code
}

func groupErr(code, groupID, name, msg string) error {
	return &GroupError{Code: code, GroupID: groupID, Name: name, Msg: msg}
}

// GroupErrorCode returns the stable public error code for a *GroupError.
func GroupErrorCode(err error) string {
	var ge *GroupError
	if errors.As(err, &ge) && ge != nil {
		return ge.Code
	}
	return ""
}

// FormatGroupDisplay renders a group as "<name>(@group:<id>)" when a display
// name is known, otherwise "@group:<id>".
func FormatGroupDisplay(groupID, name string) string {
	id := strings.ToLower(strings.TrimSpace(groupID))
	cleanName := strings.TrimSpace(name)
	if id == "" {
		return cleanName
	}
	addr := "@group:" + id
	if cleanName == "" {
		return addr
	}
	return fmt.Sprintf("%s(%s)", cleanName, addr)
}

// FormatGroupLeadUnavailableMessage renders a user-facing error for an
// unassigned or non-READY tier-2 group lead.
func FormatGroupLeadUnavailableMessage(groupID, name string) string {
	label := FormatGroupDisplay(groupID, name)
	if label == "" {
		label = "target group"
	}
	return fmt.Sprintf("二级组 %s 暂无可用 READY 组长（group_lead_unavailable）", label)
}

// TierRouteBlockedError reports a message blocked by two_tier control rules.
type TierRouteBlockedError struct {
	FromGroup       string
	FromGroupName   string
	ToGroup         string
	ToGroupName     string
	SuggestedTarget string
	SuggestedName   string
	Reason          string
}

func (e *TierRouteBlockedError) Error() string {
	if e == nil {
		return "tier_route_blocked"
	}
	return FormatTierRouteBlockedMessage(e.FromGroup, e.FromGroupName, e.ToGroup, e.ToGroupName, e.SuggestedTarget, e.SuggestedName, e.Reason)
}

// FormatTierRouteBlockedMessage produces sanitized, actionable guidance for
// two_tier route blocks while always showing Chinese group names when known.
func FormatTierRouteBlockedMessage(fromGroup, fromGroupName, toGroup, toGroupName, suggestedTarget, suggestedName, reason string) string {
	fromLabel := FormatGroupDisplay(fromGroup, fromGroupName)
	if fromLabel == "" {
		fromLabel = "直属总控"
	}
	toLabel := FormatGroupDisplay(toGroup, toGroupName)
	if toLabel == "" {
		toLabel = "目标"
	}
	switch reason {
	case "member_to_master":
		if suggestedTarget != "" {
			sug := suggestedTarget
			if suggestedName != "" && strings.HasPrefix(strings.ToLower(suggestedTarget), "@group:") {
				sug = fmt.Sprintf("%s(%s)", suggestedName, suggestedTarget)
			}
			return fmt.Sprintf("二级控制已拦截：%s 普通成员禁止直连 @master；请改发本组组长 %s（或使用合法 --ref 回复总控原消息）", fromLabel, sug)
		}
		return fmt.Sprintf("二级控制已拦截：%s 普通成员禁止直连 @master（可使用合法 --ref 回复总控原消息）", fromLabel)
	case "master_to_member":
		if suggestedTarget != "" {
			sug := suggestedTarget
			if suggestedName != "" && strings.HasPrefix(strings.ToLower(suggestedTarget), "@group:") {
				sug = fmt.Sprintf("%s(%s)", suggestedName, suggestedTarget)
			}
			return fmt.Sprintf("二级控制已拦截：@master 默认禁止直接穿透 %s 组员；请改发组长 %s，或紧急时显式加 --bypass-tier", toLabel, sug)
		}
		return fmt.Sprintf("二级控制已拦截：@master 默认禁止直接穿透 %s 组员；请紧急时显式加 --bypass-tier", toLabel)
	default:
		if suggestedTarget != "" {
			sug := suggestedTarget
			if suggestedName != "" && strings.HasPrefix(strings.ToLower(suggestedTarget), "@group:") {
				sug = fmt.Sprintf("%s(%s)", suggestedName, suggestedTarget)
			}
			return fmt.Sprintf("二级控制已拦截：跨组通讯（%s → %s）默认经组长协调；请改发 %s（或使用合法 --ref 回复对方原消息）", fromLabel, toLabel, sug)
		}
		return fmt.Sprintf("二级控制已拦截：跨组通讯（%s → %s）默认经组长协调（可使用合法 --ref 回复对方原消息）", fromLabel, toLabel)
	}
}

func initGroupsSchema(db *sql.DB) error {
	for _, item := range []struct {
		table  string
		column string
		ddl    string
	}{
		{"projects", "tier_mode", "ALTER TABLE projects ADD COLUMN tier_mode TEXT NOT NULL DEFAULT 'flat'"},
		{"projects", "cross_group_policy", "ALTER TABLE projects ADD COLUMN cross_group_policy TEXT NOT NULL DEFAULT 'via_lead'"},
		{"members", "group_id", "ALTER TABLE members ADD COLUMN group_id TEXT NOT NULL DEFAULT ''"},
	} {
		var exists bool
		query := fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM pragma_table_info('%s') WHERE name=?)", item.table)
		if err := db.QueryRow(query, item.column).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := db.Exec(item.ddl); err != nil {
				return err
			}
		}
	}
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS groups (
	project TEXT NOT NULL,
	group_id TEXT NOT NULL,
	name TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT '',
	scope TEXT NOT NULL DEFAULT '',
	lead_member_id TEXT NOT NULL DEFAULT '',
	lead_epoch INTEGER NOT NULL DEFAULT 1,
	version INTEGER NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY(project, group_id)
);
CREATE INDEX IF NOT EXISTS groups_project_lead ON groups(project, lead_member_id) WHERE lead_member_id<>'';
`)
	return err
}

func validGroupID(id string) bool {
	return groupIDPattern.MatchString(id) && !reservedGroupIDNames[id]
}

func normalizeGroupIDInput(raw string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if id == "" {
		return "", nil
	}
	if !groupIDPattern.MatchString(id) {
		return "", groupErr("group_invalid_field", id, "", "group_id must match ^[a-z0-9][a-z0-9._-]{0,31}$")
	}
	if reservedGroupIDNames[id] {
		return "", groupErr("group_invalid_field", id, "", fmt.Sprintf("group_id %q is reserved", id))
	}
	return id, nil
}

func cleanGroupText(raw string, maxRunes int, required bool, label string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", groupErr("group_invalid_field", "", "", label+" must be valid UTF-8")
	}
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if required && cleaned == "" {
		return "", groupErr("group_invalid_field", "", "", label+" is required")
	}
	if len([]rune(cleaned)) > maxRunes {
		return "", groupErr("group_invalid_field", "", "", fmt.Sprintf("%s exceeds %d characters", label, maxRunes))
	}
	return cleaned, nil
}

func asciiGroupSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else if r < 0x80 && unicode.IsSpace(r) {
			b.WriteByte('-')
		}
	}
	s := groupSlugNonASCII.ReplaceAllString(b.String(), "-")
	s = groupSlugMultiDash.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-._")
	if len(s) > 24 {
		s = strings.Trim(s[:24], "-._")
	}
	if s == "" || !groupIDPattern.MatchString(s) || reservedGroupIDNames[s] {
		return ""
	}
	return s
}

func generateGroupIDTx(tx *sql.Tx, project, name string) (string, error) {
	slug := asciiGroupSlug(name)
	if slug != "" {
		for n := 1; n < 1000; n++ {
			candidate := slug
			if n > 1 {
				suffix := fmt.Sprintf("-%d", n)
				base := slug
				if len(base)+len(suffix) > 32 {
					base = strings.Trim(base[:32-len(suffix)], "-._")
				}
				candidate = base + suffix
			}
			if !validGroupID(candidate) {
				continue
			}
			var exists bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM groups WHERE project=? AND group_id=?)`, project, candidate).Scan(&exists); err != nil {
				return "", err
			}
			if !exists {
				return candidate, nil
			}
		}
	}
	for n := 1; n < 100000; n++ {
		candidate := fmt.Sprintf("g%d", n)
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM groups WHERE project=? AND group_id=?)`, project, candidate).Scan(&exists); err != nil {
			return "", err
		}
		if !exists {
			return candidate, nil
		}
	}
	return "", errors.New("unable to allocate group_id")
}

func parseMemberAliasesList(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		a := strings.TrimSpace(p)
		if a == "" {
			continue
		}
		a = strings.TrimPrefix(a, "@")
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "master" {
			return nil, groupErr("group_invalid_field", "", "", "@master cannot be assigned to a tier-2 group")
		}
		if !safeAlias.MatchString(a) {
			return nil, groupErr("group_invalid_field", "", "", fmt.Sprintf("invalid member alias %q", p))
		}
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out, nil
}

func tableHasColumnTx(tx *sql.Tx, table, column string) (bool, error) {
	var exists bool
	q := fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM pragma_table_info('%s') WHERE name=?)", table)
	err := tx.QueryRow(q, column).Scan(&exists)
	return exists, err
}

func tableExistsTx(tx *sql.Tx, table string) (bool, error) {
	var exists bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, table).Scan(&exists)
	return exists, err
}

// vacateGroupLeadTx clears any group led by memberID inside the caller's
// transaction and emits GROUP_LEAD_VACATED with "<group_id>:<member_alias>".
func vacateGroupLeadTx(tx *sql.Tx, project, memberID, memberAlias string, now, eventVersion int64) (string, error) {
	if project == "" || memberID == "" {
		return "", nil
	}
	var groupID string
	err := tx.QueryRow(`SELECT group_id FROM groups WHERE project=? AND lead_member_id=? LIMIT 1`, project, memberID).Scan(&groupID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE groups SET lead_member_id='',version=version+1,updated_at=? WHERE project=? AND group_id=? AND lead_member_id=?`,
		now, project, groupID, memberID); err != nil {
		return "", err
	}
	tag := groupID + ":" + memberAlias
	if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,'GROUP_LEAD_VACATED',?,?,?)`,
		project, memberID, tag, now, eventVersion); err != nil {
		return "", err
	}
	return groupID, nil
}

func normalizeTargetAddress(address string) (string, error) {
	if strings.EqualFold(address, "master") {
		return "", errors.New("master target must use @master")
	}
	if strings.EqualFold(address, "@master") {
		if len(address) != len("@master") {
			return "", errors.New("@master must use ASCII case variation only")
		}
		for i := range address {
			if address[i] >= 0x80 {
				return "", errors.New("@master must use ASCII case variation only")
			}
		}
		return "@master", nil
	}
	if len(address) >= 7 && strings.EqualFold(address[:7], "@group:") {
		for i := 0; i < 7; i++ {
			if address[i] >= 0x80 {
				return "", groupErr("group_invalid_field", "", "", "@group: prefix must use ASCII characters only")
			}
		}
		rawID := strings.TrimSpace(address[7:])
		if rawID == "" || strings.IndexFunc(rawID, func(r rune) bool { return r >= 0x80 }) >= 0 {
			return "", groupErr("group_invalid_field", rawID, "", "invalid @group:<id> address")
		}
		gid := strings.ToLower(rawID)
		if !groupIDPattern.MatchString(gid) || reservedGroupIDNames[gid] {
			return "", groupErr("group_invalid_field", gid, "", fmt.Sprintf("invalid @group:%s address", gid))
		}
		return "@group:" + gid, nil
	}
	return address, nil
}

func resolveGroupLeadTargetTx(q sqlRowQueryer, project, groupID string) (Member, error) {
	var name, leadID string
	err := q.QueryRow(`SELECT name,lead_member_id FROM groups WHERE project=? AND group_id=?`, project, groupID).Scan(&name, &leadID)
	if errors.Is(err, sql.ErrNoRows) {
		return Member{}, groupErr("group_not_found", groupID, "", fmt.Sprintf("group @group:%s was not found in this project", groupID))
	}
	if err != nil {
		return Member{}, err
	}
	if leadID == "" {
		return Member{}, groupErr("group_lead_unavailable", groupID, name, FormatGroupLeadUnavailableMessage(groupID, name))
	}
	var m Member
	err = q.QueryRow(`SELECT id,project,platform,alias,role,peer,state,group_id,machine_id,machine_name FROM members WHERE project=? AND id=? AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))`, project, leadID).
		Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State, &m.GroupID, &m.MachineID, &m.MachineName)
	if errors.Is(err, sql.ErrNoRows) {
		return Member{}, groupErr("group_lead_unavailable", groupID, name, FormatGroupLeadUnavailableMessage(groupID, name))
	}
	if err != nil {
		return Member{}, err
	}
	var main string
	if err := q.QueryRow(`SELECT main_id FROM projects WHERE id=?`, project).Scan(&main); err == nil {
		m.Main = main == m.ID
	}
	return m, nil
}

type groupLeadState struct {
	exists    bool
	name      string
	leadID    string
	leadAlias string
	leadReady bool
}

func lookupGroupLeadState(q sqlRowQueryer, project, groupID string) (groupLeadState, error) {
	if groupID == "" {
		return groupLeadState{}, nil
	}
	var st groupLeadState
	err := q.QueryRow(`SELECT g.name,g.lead_member_id,COALESCE(m.alias,''),
		CASE WHEN m.id IS NOT NULL AND m.state='READY' AND m.native NOT LIKE 'retired:%'
		     AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))
		     THEN 1 ELSE 0 END
		FROM groups g
		LEFT JOIN members m ON m.id=g.lead_member_id AND m.project=g.project
		WHERE g.project=? AND g.group_id=?`, project, groupID).
		Scan(&st.name, &st.leadID, &st.leadAlias, &st.leadReady)
	if errors.Is(err, sql.ErrNoRows) {
		return groupLeadState{}, nil
	}
	if err != nil {
		return groupLeadState{}, err
	}
	st.exists = true
	return st, nil
}

// checkTwoTierRoute enforces the R6.8 A1 two_tier control matrix identically
// for mailResolve and mailSend before samePlatformNativeError so blocked
// routes never leak native session/peer IDs.
func checkTwoTierRoute(q sqlRowQueryer, project string, me, target Member, hasValidRef, bypassTier bool) error {
	var tierMode, crossPolicy, mainID string
	if err := q.QueryRow(`SELECT tier_mode,cross_group_policy,main_id FROM projects WHERE id=?`, project).Scan(&tierMode, &crossPolicy, &mainID); err != nil {
		return err
	}
	if tierMode != "two_tier" {
		return nil
	}
	// Legal --ref reply escape hatch (single reply to reverse-direction message).
	if hasValidRef {
		return nil
	}
	meIsMain := mainID != "" && me.ID == mainID
	targetIsMain := mainID != "" && target.ID == mainID

	fromGroup := me.GroupID
	toGroup := target.GroupID
	if meIsMain {
		fromGroup = ""
	}
	if targetIsMain {
		toGroup = ""
	}

	// Ungrouped <-> ungrouped, master <-> ungrouped, same group <-> same group.
	if fromGroup == toGroup {
		return nil
	}

	fromSt, err := lookupGroupLeadState(q, project, fromGroup)
	if err != nil {
		return err
	}
	toSt, err := lookupGroupLeadState(q, project, toGroup)
	if err != nil {
		return err
	}
	meIsLead := fromSt.exists && fromSt.leadReady && fromSt.leadID == me.ID
	targetIsLead := toSt.exists && toSt.leadReady && toSt.leadID == target.ID

	// Master <-> group lead.
	if (meIsMain && targetIsLead) || (targetIsMain && meIsLead) {
		return nil
	}
	// Group member -> @master.
	if targetIsMain && fromGroup != "" {
		// Escape hatch: own group has no available READY lead.
		if !fromSt.exists || !fromSt.leadReady {
			return nil
		}
		return &TierRouteBlockedError{
			FromGroup:       fromGroup,
			FromGroupName:   fromSt.name,
			ToGroup:         "",
			SuggestedTarget: "@group:" + fromGroup,
			SuggestedName:   fromSt.name,
			Reason:          "member_to_master",
		}
	}
	// @master -> group member.
	if meIsMain && toGroup != "" {
		if bypassTier {
			return nil
		}
		// Escape hatch: target group has no available READY lead.
		if !toSt.exists || !toSt.leadReady {
			return nil
		}
		return &TierRouteBlockedError{
			FromGroup:       "",
			ToGroup:         toGroup,
			ToGroupName:     toSt.name,
			SuggestedTarget: "@group:" + toGroup,
			SuggestedName:   toSt.name,
			Reason:          "master_to_member",
		}
	}
	// Group lead <-> group lead.
	if meIsLead && targetIsLead {
		return nil
	}
	// Ungrouped <-> group lead is always allowed.
	if (fromGroup == "" && targetIsLead) || (meIsLead && toGroup == "") {
		return nil
	}
	// Remaining cross-group / ungrouped <-> grouped-member paths.
	if crossPolicy == "allow" {
		return nil
	}
	// Escape hatch: either sender's group or target's group has no available READY lead.
	if fromGroup != "" && (!fromSt.exists || !fromSt.leadReady) {
		return nil
	}
	if toGroup != "" && (!toSt.exists || !toSt.leadReady) {
		return nil
	}
	suggestedTarget := ""
	suggestedName := ""
	if toGroup != "" && toSt.exists && toSt.leadReady {
		suggestedTarget = "@group:" + toGroup
		suggestedName = toSt.name
	} else if fromGroup != "" && fromSt.exists && fromSt.leadReady {
		suggestedTarget = "@group:" + fromGroup
		suggestedName = fromSt.name
	}
	return &TierRouteBlockedError{
		FromGroup:       fromGroup,
		FromGroupName:   fromSt.name,
		ToGroup:         toGroup,
		ToGroupName:     toSt.name,
		SuggestedTarget: suggestedTarget,
		SuggestedName:   suggestedName,
		Reason:          "cross_group",
	}
}

func loadGroupSummaryTx(q sqlRowQueryer, project, groupID string) (GroupSummary, error) {
	var g GroupSummary
	err := q.QueryRow(`SELECT g.group_id,g.name,g.kind,g.scope,
		CASE WHEN m.id IS NOT NULL AND m.state='READY' AND m.native NOT LIKE 'retired:%'
		     AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))
		     THEN m.alias ELSE '' END,
		g.lead_epoch,g.version,g.created_at,g.updated_at,
		(SELECT COUNT(*) FROM members mm WHERE mm.project=g.project AND mm.group_id=g.group_id AND mm.native NOT LIKE 'retired:%'
		 AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=mm.id AND x.state IN ('LEFT','WITHDRAWN'))),
		(SELECT COUNT(*) FROM members mm WHERE mm.project=g.project AND mm.group_id=g.group_id AND mm.state='PENDING' AND mm.native NOT LIKE 'retired:%'
		 AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=mm.id AND x.state IN ('LEFT','WITHDRAWN'))),
		(SELECT COUNT(*) FROM members mm WHERE mm.project=g.project AND mm.group_id=g.group_id AND mm.state='READY' AND mm.native NOT LIKE 'retired:%'
		 AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=mm.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN')))
		FROM groups g
		LEFT JOIN members m ON m.id=g.lead_member_id AND m.project=g.project
		WHERE g.project=? AND g.group_id=?`, project, groupID).
		Scan(&g.GroupID, &g.Name, &g.Kind, &g.Scope, &g.LeadAlias, &g.LeadEpoch, &g.Version, &g.CreatedAt, &g.UpdatedAt,
			&g.MemberCount, &g.PendingVerifyCount, &g.ReadyCount)
	return g, err
}

func listGroupsTx(db interface {
	Query(query string, args ...any) (*sql.Rows, error)
}, project string) ([]GroupSummary, error) {
	rows, err := db.Query(`SELECT g.group_id,g.name,g.kind,g.scope,
		CASE WHEN m.id IS NOT NULL AND m.state='READY' AND m.native NOT LIKE 'retired:%'
		     AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))
		     THEN m.alias ELSE '' END,
		g.lead_epoch,g.version,g.created_at,g.updated_at,
		(SELECT COUNT(*) FROM members mm WHERE mm.project=g.project AND mm.group_id=g.group_id AND mm.native NOT LIKE 'retired:%'
		 AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=mm.id AND x.state IN ('LEFT','WITHDRAWN'))),
		(SELECT COUNT(*) FROM members mm WHERE mm.project=g.project AND mm.group_id=g.group_id AND mm.state='PENDING' AND mm.native NOT LIKE 'retired:%'
		 AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=mm.id AND x.state IN ('LEFT','WITHDRAWN'))),
		(SELECT COUNT(*) FROM members mm WHERE mm.project=g.project AND mm.group_id=g.group_id AND mm.state='READY' AND mm.native NOT LIKE 'retired:%'
		 AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=mm.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN')))
		FROM groups g
		LEFT JOIN members m ON m.id=g.lead_member_id AND m.project=g.project
		WHERE g.project=?
		ORDER BY g.created_at ASC, g.group_id ASC`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]GroupSummary, 0)
	for rows.Next() {
		var g GroupSummary
		if err := rows.Scan(&g.GroupID, &g.Name, &g.Kind, &g.Scope, &g.LeadAlias, &g.LeadEpoch, &g.Version, &g.CreatedAt, &g.UpdatedAt,
			&g.MemberCount, &g.PendingVerifyCount, &g.ReadyCount); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) fillMasterAndLeadHints(r Request, out *Response) error {
	var memberID, project, state, mainID string
	err := s.db.QueryRow(`SELECT m.id,m.project,m.state,p.main_id FROM members m JOIN projects p ON p.id=m.project
		WHERE m.platform=? AND ((m.native=?) OR (?=1 AND lower(m.native)=?))
		AND m.state='READY' AND m.native NOT LIKE 'retired:%'
		AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))`,
		r.Platform, r.Native, boolInt(uuidNative.MatchString(r.Native)), strings.ToLower(r.Native)).
		Scan(&memberID, &project, &state, &mainID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if mainID == memberID {
		groups, err := listGroupsTx(s.db, project)
		if err != nil {
			return err
		}
		if len(groups) > 0 {
			var tierMode string
			_ = s.db.QueryRow(`SELECT tier_mode FROM projects WHERE id=?`, project).Scan(&tierMode)
			parts := make([]string, 0, len(groups))
			for _, g := range groups {
				leadLabel := "组长空缺!"
				if g.LeadAlias != "" {
					leadLabel = "组长@" + g.LeadAlias
				}
				parts = append(parts, fmt.Sprintf("%s(@group:%s) %s", g.Name, g.GroupID, leadLabel))
			}
			out.MasterGroupSummary = fmt.Sprintf("二级组 %d 个（%s）；模式=%s。", len(groups), strings.Join(parts, "、"), tierMode)
		}
	}
	var lgID, lgName string
	var lgEpoch int64
	err = s.db.QueryRow(`SELECT group_id,name,lead_epoch FROM groups WHERE project=? AND lead_member_id=? LIMIT 1`, project, memberID).
		Scan(&lgID, &lgName, &lgEpoch)
	if err == nil && lgID != "" {
		var memberCount, pendingCount int64
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM members WHERE project=? AND group_id=? AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state IN ('LEFT','WITHDRAWN'))`, project, lgID).Scan(&memberCount)
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND target_id=? AND consumed_at=0 AND state NOT IN ('CONSUMED','CLOSED_UNKNOWN')`, project, memberID).Scan(&pendingCount)
		out.LeadHint = fmt.Sprintf("你是二级组「%s」（@group:%s，代次 lead_epoch=%d）的组长，成员 %d 人、待处理 %d 条；负责本组内部协调、派工与进度收口，仅在阶段完成、跨组阻塞或需人工拍板时向 @master 汇报。", lgName, lgID, lgEpoch, memberCount, pendingCount)
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
}

func (s *Store) groupOp(r Request, me Member) (Response, error) {
	if me.State != "READY" {
		return Response{}, errors.New("member is not READY")
	}
	switch r.Op {
	case "group-list":
		return s.groupList(me.Project, me)
	case "group-create":
		if !me.Main {
			return Response{}, groupErr("group_unauthorized", "", "", "only @master or local administrator can manage groups")
		}
		return s.groupCreateTx(me.Project, me.ID, r, me)
	case "group-update":
		if !me.Main {
			return Response{}, groupErr("group_unauthorized", "", "", "only @master or local administrator can manage groups")
		}
		return s.groupUpdateTx(me.Project, r, me)
	case "group-delete":
		if !me.Main {
			return Response{}, groupErr("group_unauthorized", "", "", "only @master or local administrator can manage groups")
		}
		return s.groupDeleteTx(me.Project, r.GroupID, me)
	case "group-disband":
		if !me.Main {
			return Response{}, groupErr("group_unauthorized", "", "", "only @master or local administrator can manage groups")
		}
		return s.groupDisbandTx(me.Project, me.ID, r.GroupID, me)
	case "group-lead":
		if !me.Main {
			return Response{}, groupErr("group_unauthorized", "", "", "only @master or local administrator can manage groups")
		}
		return s.groupSetLeadTx(me.Project, me.ID, r, me)
	case "group-assign":
		if !me.Main {
			return Response{}, groupErr("group_unauthorized", "", "", "only @master or local administrator can manage groups")
		}
		return s.groupAssignTx(me.Project, me.ID, r, me)
	case "project-tier":
		if !me.Main {
			return Response{}, groupErr("group_unauthorized", "", "", "only @master or local administrator can manage tier mode")
		}
		return s.projectTierTx(me.Project, r, me)
	default:
		return Response{}, errors.New("unknown group operation")
	}
}

func (s *Store) AdminGroupCreate(r Request) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !uuidNative.MatchString(r.Project) {
		return Response{}, errors.New("project not found")
	}
	return s.groupCreateTx(strings.ToLower(r.Project), "local-admin", r, Member{})
}

func (s *Store) AdminGroupUpdate(r Request) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !uuidNative.MatchString(r.Project) {
		return Response{}, errors.New("project not found")
	}
	return s.groupUpdateTx(strings.ToLower(r.Project), r, Member{})
}

func (s *Store) AdminGroupDelete(project, groupID string) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !uuidNative.MatchString(project) {
		return Response{}, errors.New("project not found")
	}
	return s.groupDeleteTx(strings.ToLower(project), groupID, Member{})
}

func (s *Store) AdminGroupDisband(project, groupID string) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !uuidNative.MatchString(project) {
		return Response{}, errors.New("project not found")
	}
	return s.groupDisbandTx(strings.ToLower(project), "local-admin", groupID, Member{})
}

func (s *Store) AdminGroupSetLead(r Request) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !uuidNative.MatchString(r.Project) {
		return Response{}, errors.New("project not found")
	}
	return s.groupSetLeadTx(strings.ToLower(r.Project), "local-admin", r, Member{})
}

func (s *Store) AdminGroupAssignMember(r Request) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !uuidNative.MatchString(r.Project) {
		return Response{}, errors.New("project not found")
	}
	return s.groupAssignTx(strings.ToLower(r.Project), "local-admin", r, Member{})
}

func (s *Store) AdminProjectTier(r Request) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !uuidNative.MatchString(r.Project) {
		return Response{}, errors.New("project not found")
	}
	return s.projectTierTx(strings.ToLower(r.Project), r, Member{})
}

func (s *Store) groupList(project string, self Member) (Response, error) {
	var tierMode, crossPolicy string
	var version int64
	if err := s.db.QueryRow(`SELECT version,tier_mode,cross_group_policy FROM projects WHERE id=?`, project).Scan(&version, &tierMode, &crossPolicy); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("project not found")
		}
		return Response{}, err
	}
	groups, err := listGroupsTx(s.db, project)
	if err != nil {
		return Response{}, err
	}
	return Response{
		Project:          project,
		Version:          version,
		TierMode:         tierMode,
		CrossGroupPolicy: crossPolicy,
		Groups:           groups,
		Self:             publicMember(self),
	}, nil
}

func lookupAssignableMemberTx(tx *sql.Tx, project, mainID, alias string, requireReady bool) (Member, error) {
	var m Member
	var exitState string
	err := tx.QueryRow(`SELECT m.id,m.project,m.platform,m.alias,m.state,m.group_id,COALESCE(x.state,'')
		FROM members m
		LEFT JOIN member_exits x ON x.member_id=m.id
		WHERE m.project=? AND m.alias=? AND m.native NOT LIKE 'retired:%'`, project, alias).
		Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.State, &m.GroupID, &exitState)
	if errors.Is(err, sql.ErrNoRows) {
		return Member{}, groupErr("member_not_found", "", "", fmt.Sprintf("member @%s not found or already retired in project", alias))
	}
	if err != nil {
		return Member{}, err
	}
	if exitState == "LEFT" || exitState == "WITHDRAWN" {
		return Member{}, groupErr("member_not_found", "", "", fmt.Sprintf("member @%s not found or already retired in project", alias))
	}
	if m.ID == mainID {
		return Member{}, groupErr("group_invalid_field", "", "", "@master cannot belong to a tier-2 group")
	}
	if exitState == "HANDOFF" {
		m.State = "HANDOFF"
	}
	if requireReady && m.State != "READY" {
		return Member{}, groupErr("target_not_ready", "", "", fmt.Sprintf("member @%s is not READY (state=%s)", alias, m.State))
	}
	return m, nil
}

func (s *Store) groupCreateTx(project, actorID string, r Request, self Member) (Response, error) {
	name, err := cleanGroupText(r.GroupName, maxGroupNameRunes, true, "group name")
	if err != nil {
		return Response{}, err
	}
	kind, err := cleanGroupText(r.GroupKind, maxGroupKindRunes, false, "group kind")
	if err != nil {
		return Response{}, err
	}
	scope, err := cleanGroupText(r.GroupScope, maxGroupScopeRunes, false, "group scope")
	if err != nil {
		return Response{}, err
	}
	gid, err := normalizeGroupIDInput(r.GroupID)
	if err != nil {
		return Response{}, err
	}
	memberAliases, err := parseMemberAliasesList(r.MemberAliases)
	if err != nil {
		return Response{}, err
	}
	leadAlias := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(r.Target), "@"))
	if leadAlias != "" {
		if leadAlias == "master" {
			return Response{}, groupErr("group_invalid_field", "", "", "@master cannot be a tier-2 group lead")
		}
		if !safeAlias.MatchString(leadAlias) {
			return Response{}, groupErr("group_invalid_field", "", "", fmt.Sprintf("invalid lead alias %q", r.Target))
		}
		found := false
		for _, a := range memberAliases {
			if a == leadAlias {
				found = true
				break
			}
		}
		if !found {
			memberAliases = append(memberAliases, leadAlias)
		}
	}

	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()

	var version int64
	var mainID string
	if err := tx.QueryRow(`SELECT version,main_id FROM projects WHERE id=?`, project).Scan(&version, &mainID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("project not found")
		}
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	if gid == "" {
		gid, err = generateGroupIDTx(tx, project, name)
		if err != nil {
			return Response{}, err
		}
	} else {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM groups WHERE project=? AND group_id=?)`, project, gid).Scan(&exists); err != nil {
			return Response{}, err
		}
		if exists {
			return Response{}, groupErr("group_already_exists", gid, name, fmt.Sprintf("group @group:%s already exists", gid))
		}
	}

	toAssign := make([]Member, 0, len(memberAliases))
	var leadMember Member
	for _, a := range memberAliases {
		isLead := leadAlias != "" && a == leadAlias
		m, err := lookupAssignableMemberTx(tx, project, mainID, a, isLead)
		if err != nil {
			return Response{}, err
		}
		var otherLeadGroup string
		err = tx.QueryRow(`SELECT group_id FROM groups WHERE project=? AND lead_member_id=? LIMIT 1`, project, m.ID).Scan(&otherLeadGroup)
		if err == nil && otherLeadGroup != "" {
			return Response{}, groupErr("group_lead_conflict", otherLeadGroup, "", fmt.Sprintf("member @%s is currently lead of group @group:%s", m.Alias, otherLeadGroup))
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Response{}, err
		}
		toAssign = append(toAssign, m)
		if isLead {
			leadMember = m
		}
	}

	now := time.Now().Unix()
	if _, err := tx.Exec(`INSERT INTO groups(project,group_id,name,kind,scope,lead_member_id,lead_epoch,version,created_at,updated_at)
		VALUES(?,?,?,?,?,?,1,1,?,?)`, project, gid, name, kind, scope, leadMember.ID, now, now); err != nil {
		return Response{}, err
	}
	for _, m := range toAssign {
		if _, err := tx.Exec(`UPDATE members SET group_id=? WHERE id=? AND project=?`, gid, m.ID, project); err != nil {
			return Response{}, err
		}
	}
	res, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, project, version)
	if err != nil {
		return Response{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Response{}, errors.New("stale project version")
	}
	if leadMember.ID != "" {
		if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,'GROUP_LEAD_CHANGED',?,?,?)`,
			project, leadMember.ID, gid+":"+leadMember.Alias, now, version+1); err != nil {
			return Response{}, err
		}
	}
	summary, err := loadGroupSummaryTx(tx, project, gid)
	if err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{
		Project: project,
		State:   "GROUP_CREATED",
		Version: version + 1,
		Group:   &summary,
		Self:    publicMember(self),
	}, nil
}

func (s *Store) groupUpdateTx(project string, r Request, self Member) (Response, error) {
	gid, err := normalizeGroupIDInput(r.GroupID)
	if err != nil || gid == "" {
		if err != nil {
			return Response{}, err
		}
		return Response{}, groupErr("group_invalid_field", "", "", "group_id is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var version int64
	if err := tx.QueryRow(`SELECT version FROM projects WHERE id=?`, project).Scan(&version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("project not found")
		}
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	var curName, curKind, curScope string
	if err := tx.QueryRow(`SELECT name,kind,scope FROM groups WHERE project=? AND group_id=?`, project, gid).Scan(&curName, &curKind, &curScope); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, groupErr("group_not_found", gid, "", fmt.Sprintf("group @group:%s was not found", gid))
		}
		return Response{}, err
	}
	name, kind, scope := curName, curKind, curScope
	if strings.TrimSpace(r.GroupName) != "" {
		name, err = cleanGroupText(r.GroupName, maxGroupNameRunes, true, "group name")
		if err != nil {
			return Response{}, err
		}
	}
	if r.GroupKind != "" || r.Clear {
		kind, err = cleanGroupText(r.GroupKind, maxGroupKindRunes, false, "group kind")
		if err != nil {
			return Response{}, err
		}
	}
	if r.GroupScope != "" || r.Clear {
		scope, err = cleanGroupText(r.GroupScope, maxGroupScopeRunes, false, "group scope")
		if err != nil {
			return Response{}, err
		}
	}
	now := time.Now().Unix()
	if _, err := tx.Exec(`UPDATE groups SET name=?,kind=?,scope=?,version=version+1,updated_at=? WHERE project=? AND group_id=?`,
		name, kind, scope, now, project, gid); err != nil {
		return Response{}, err
	}
	res, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, project, version)
	if err != nil {
		return Response{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Response{}, errors.New("stale project version")
	}
	summary, err := loadGroupSummaryTx(tx, project, gid)
	if err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: project, State: "GROUP_UPDATED", Version: version + 1, Group: &summary, Self: publicMember(self)}, nil
}

func (s *Store) groupDeleteTx(project, rawGID string, self Member) (Response, error) {
	gid, err := normalizeGroupIDInput(rawGID)
	if err != nil || gid == "" {
		if err != nil {
			return Response{}, err
		}
		return Response{}, groupErr("group_invalid_field", "", "", "group_id is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var version int64
	if err := tx.QueryRow(`SELECT version FROM projects WHERE id=?`, project).Scan(&version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("project not found")
		}
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	var name string
	if err := tx.QueryRow(`SELECT name FROM groups WHERE project=? AND group_id=?`, project, gid).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, groupErr("group_not_found", gid, "", fmt.Sprintf("group @group:%s was not found", gid))
		}
		return Response{}, err
	}
	var memberCount int64
	if err := tx.QueryRow(`SELECT COUNT(*) FROM members WHERE project=? AND group_id=? AND native NOT LIKE 'retired:%'
		AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state IN ('LEFT','WITHDRAWN'))`, project, gid).Scan(&memberCount); err != nil {
		return Response{}, err
	}
	if memberCount > 0 {
		return Response{}, groupErr("group_not_empty", gid, name, fmt.Sprintf("group %s still has %d active/pending/handoff member(s); use disband instead", FormatGroupDisplay(gid, name), memberCount))
	}
	if hasTasksGroup, err := tableHasColumnTx(tx, "tasks", "group_id"); err != nil {
		return Response{}, err
	} else if hasTasksGroup {
		var openTasks int64
		if err := tx.QueryRow(`SELECT COUNT(*) FROM tasks WHERE project=? AND group_id=? AND state NOT IN ('DONE','CANCELLED')`, project, gid).Scan(&openTasks); err != nil {
			return Response{}, err
		}
		if openTasks > 0 {
			return Response{}, groupErr("group_not_empty", gid, name, fmt.Sprintf("group %s still has %d open task(s); use disband instead", FormatGroupDisplay(gid, name), openTasks))
		}
	}
	if _, err := tx.Exec(`DELETE FROM groups WHERE project=? AND group_id=?`, project, gid); err != nil {
		return Response{}, err
	}
	res, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, project, version)
	if err != nil {
		return Response{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Response{}, errors.New("stale project version")
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: project, State: "GROUP_DELETED", Version: version + 1, GroupID: gid, Self: publicMember(self)}, nil
}

func (s *Store) groupDisbandTx(project, actorID, rawGID string, self Member) (Response, error) {
	gid, err := normalizeGroupIDInput(rawGID)
	if err != nil || gid == "" {
		if err != nil {
			return Response{}, err
		}
		return Response{}, groupErr("group_invalid_field", "", "", "group_id is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var version int64
	if err := tx.QueryRow(`SELECT version FROM projects WHERE id=?`, project).Scan(&version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("project not found")
		}
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	var name, leadID string
	if err := tx.QueryRow(`SELECT name,lead_member_id FROM groups WHERE project=? AND group_id=?`, project, gid).Scan(&name, &leadID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, groupErr("group_not_found", gid, "", fmt.Sprintf("group @group:%s was not found", gid))
		}
		return Response{}, err
	}
	formerLeadAlias := ""
	if leadID != "" {
		_ = tx.QueryRow(`SELECT alias FROM members WHERE id=? AND project=?`, leadID, project).Scan(&formerLeadAlias)
	}
	// Release all non-retired members (including READY/PENDING/HANDOFF and former lead) back to @master direct.
	if _, err := tx.Exec(`UPDATE members SET group_id='' WHERE project=? AND group_id=? AND native NOT LIKE 'retired:%'
		AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state IN ('LEFT','WITHDRAWN'))`, project, gid); err != nil {
		return Response{}, err
	}
	now := time.Now().Unix()
	if hasTasksGroup, err := tableHasColumnTx(tx, "tasks", "group_id"); err != nil {
		return Response{}, err
	} else if hasTasksGroup {
		rows, err := tx.Query(`SELECT task_id,version FROM tasks WHERE project=? AND group_id=?`, project, gid)
		if err != nil {
			return Response{}, err
		}
		type taskRef struct {
			id      string
			version int64
		}
		var taskRefs []taskRef
		for rows.Next() {
			var tr taskRef
			if err := rows.Scan(&tr.id, &tr.version); err != nil {
				rows.Close()
				return Response{}, err
			}
			taskRefs = append(taskRefs, tr)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return Response{}, err
		}
		if err := rows.Close(); err != nil {
			return Response{}, err
		}
		for _, tr := range taskRefs {
			if _, err := tx.Exec(`UPDATE tasks SET group_id='',version=version+1,updated_at=?,updated_by=? WHERE project=? AND task_id=?`,
				now, actorID, project, tr.id); err != nil {
				return Response{}, err
			}
			if _, err := tx.Exec(`INSERT INTO task_events(project,task_id,actor_id,kind,detail,version,at) VALUES(?,?,?,?,?,?,?)`,
				project, tr.id, actorID, "GROUP_DISBANDED", "from "+gid, tr.version+1, now); err != nil {
				return Response{}, err
			}
		}
	}
	// Clean any unexpired mode='rotate' grants on former lead when schema supports it.
	if leadID != "" {
		if hasMode, err := tableHasColumnTx(tx, "session_takeover_grants", "mode"); err == nil && hasMode {
			if _, err := tx.Exec(`DELETE FROM session_takeover_grants WHERE project=? AND from_member_id=? AND mode='rotate'`, project, leadID); err != nil {
				return Response{}, err
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM groups WHERE project=? AND group_id=?`, project, gid); err != nil {
		return Response{}, err
	}
	res, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, project, version)
	if err != nil {
		return Response{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Response{}, errors.New("stale project version")
	}
	eventMemberID := leadID
	if eventMemberID == "" {
		eventMemberID = actorID
	}
	tag := gid + ":" + formerLeadAlias
	if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,'GROUP_DISBANDED',?,?,?)`,
		project, eventMemberID, tag, now, version+1); err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: project, State: "GROUP_DISBANDED", Version: version + 1, GroupID: gid, Self: publicMember(self)}, nil
}

func (s *Store) groupSetLeadTx(project, actorID string, r Request, self Member) (Response, error) {
	gid, err := normalizeGroupIDInput(r.GroupID)
	if err != nil || gid == "" {
		if err != nil {
			return Response{}, err
		}
		return Response{}, groupErr("group_invalid_field", "", "", "group_id is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var version int64
	var mainID string
	if err := tx.QueryRow(`SELECT version,main_id FROM projects WHERE id=?`, project).Scan(&version, &mainID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("project not found")
		}
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	var name, curLeadID string
	var leadEpoch int64
	if err := tx.QueryRow(`SELECT name,lead_member_id,lead_epoch FROM groups WHERE project=? AND group_id=?`, project, gid).Scan(&name, &curLeadID, &leadEpoch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, groupErr("group_not_found", gid, "", fmt.Sprintf("group @group:%s was not found", gid))
		}
		return Response{}, err
	}
	now := time.Now().Unix()
	if r.Clear {
		if curLeadID == "" {
			summary, err := loadGroupSummaryTx(tx, project, gid)
			if err != nil {
				return Response{}, err
			}
			return Response{Project: project, State: "GROUP_LEAD_UPDATED", Version: version, Group: &summary, Self: publicMember(self)}, nil
		}
		var curAlias string
		_ = tx.QueryRow(`SELECT alias FROM members WHERE id=? AND project=?`, curLeadID, project).Scan(&curAlias)
		if _, err := tx.Exec(`UPDATE groups SET lead_member_id='',lead_epoch=lead_epoch+1,version=version+1,updated_at=? WHERE project=? AND group_id=?`,
			now, project, gid); err != nil {
			return Response{}, err
		}
		res, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, project, version)
		if err != nil {
			return Response{}, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return Response{}, errors.New("stale project version")
		}
		if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,'GROUP_LEAD_VACATED',?,?,?)`,
			project, curLeadID, gid+":"+curAlias, now, version+1); err != nil {
			return Response{}, err
		}
		summary, err := loadGroupSummaryTx(tx, project, gid)
		if err != nil {
			return Response{}, err
		}
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		return Response{Project: project, State: "GROUP_LEAD_UPDATED", Version: version + 1, Group: &summary, Self: publicMember(self)}, nil
	}

	alias := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(r.Target), "@"))
	if alias == "" {
		return Response{}, groupErr("group_invalid_field", gid, name, "target @alias or --clear is required")
	}
	if alias == "master" {
		return Response{}, groupErr("group_invalid_field", gid, name, "@master cannot be a tier-2 group lead")
	}
	if !safeAlias.MatchString(alias) {
		return Response{}, groupErr("group_invalid_field", gid, name, fmt.Sprintf("invalid member alias %q", r.Target))
	}
	member, err := lookupAssignableMemberTx(tx, project, mainID, alias, true)
	if err != nil {
		return Response{}, err
	}
	var otherLeadGroup string
	err = tx.QueryRow(`SELECT group_id FROM groups WHERE project=? AND lead_member_id=? AND group_id<>? LIMIT 1`, project, member.ID, gid).Scan(&otherLeadGroup)
	if err == nil && otherLeadGroup != "" {
		return Response{}, groupErr("group_lead_conflict", otherLeadGroup, "", fmt.Sprintf("member @%s is currently lead of group @group:%s", member.Alias, otherLeadGroup))
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Response{}, err
	}
	if curLeadID == member.ID && member.GroupID == gid {
		summary, err := loadGroupSummaryTx(tx, project, gid)
		if err != nil {
			return Response{}, err
		}
		return Response{Project: project, State: "GROUP_LEAD_UPDATED", Version: version, Group: &summary, Self: publicMember(self)}, nil
	}
	// Atomically promote new lead (old lead stays in this group as a normal member).
	if _, err := tx.Exec(`UPDATE members SET group_id=? WHERE id=? AND project=?`, gid, member.ID, project); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`UPDATE groups SET lead_member_id=?,lead_epoch=lead_epoch+1,version=version+1,updated_at=? WHERE project=? AND group_id=?`,
		member.ID, now, project, gid); err != nil {
		return Response{}, err
	}
	res, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, project, version)
	if err != nil {
		return Response{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Response{}, errors.New("stale project version")
	}
	if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,'GROUP_LEAD_CHANGED',?,?,?)`,
		project, member.ID, gid+":"+member.Alias, now, version+1); err != nil {
		return Response{}, err
	}
	summary, err := loadGroupSummaryTx(tx, project, gid)
	if err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: project, State: "GROUP_LEAD_UPDATED", Version: version + 1, Group: &summary, Self: publicMember(self)}, nil
}

func (s *Store) groupAssignTx(project, actorID string, r Request, self Member) (Response, error) {
	rawGID := strings.ToLower(strings.TrimSpace(r.GroupID))
	targetGID := ""
	if rawGID != "" && rawGID != "none" {
		var err error
		targetGID, err = normalizeGroupIDInput(rawGID)
		if err != nil {
			return Response{}, err
		}
	}
	single := strings.TrimSpace(r.Target) != ""
	batch := strings.TrimSpace(r.MemberAliases) != ""
	if single == batch {
		return Response{}, groupErr("group_invalid_field", targetGID, "", "supply exactly one of --target or --members")
	}
	rawList := r.Target
	if batch {
		rawList = r.MemberAliases
	}
	aliases, err := parseMemberAliasesList(rawList)
	if err != nil {
		return Response{}, err
	}
	if len(aliases) == 0 {
		return Response{}, groupErr("group_invalid_field", targetGID, "", "at least one member alias is required")
	}
	expectedLeadGID := strings.ToLower(strings.TrimSpace(r.ExpectedLeadGroupID))

	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var version int64
	var mainID string
	if err := tx.QueryRow(`SELECT version,main_id FROM projects WHERE id=?`, project).Scan(&version, &mainID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("project not found")
		}
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	if targetGID != "" {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM groups WHERE project=? AND group_id=?)`, project, targetGID).Scan(&exists); err != nil {
			return Response{}, err
		}
		if !exists {
			return Response{}, groupErr("group_not_found", targetGID, "", fmt.Sprintf("group @group:%s was not found", targetGID))
		}
	}
	now := time.Now().Unix()
	changedCount := 0
	for _, a := range aliases {
		m, err := lookupAssignableMemberTx(tx, project, mainID, a, false)
		if err != nil {
			return Response{}, err
		}
		if m.GroupID == targetGID {
			continue
		}
		var leadGroupID string
		err = tx.QueryRow(`SELECT group_id FROM groups WHERE project=? AND lead_member_id=? LIMIT 1`, project, m.ID).Scan(&leadGroupID)
		if err == nil && leadGroupID != "" && leadGroupID != targetGID {
			if !r.ForceVacateLead {
				return Response{}, groupErr("group_lead_conflict", leadGroupID, "", fmt.Sprintf("member @%s is currently lead of group @group:%s; vacate lead first or confirm force_vacate_lead", m.Alias, leadGroupID))
			}
			if expectedLeadGID != "" && expectedLeadGID != leadGroupID {
				return Response{}, groupErr("stale_version", leadGroupID, "", fmt.Sprintf("member @%s lead group changed concurrently; refresh and retry", m.Alias))
			}
			if _, err := vacateGroupLeadTx(tx, project, m.ID, m.Alias, now, version+1); err != nil {
				return Response{}, err
			}
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Response{}, err
		}
		if _, err := tx.Exec(`UPDATE members SET group_id=? WHERE id=? AND project=?`, targetGID, m.ID, project); err != nil {
			return Response{}, err
		}
		changedCount++
	}
	newVersion := version
	if changedCount > 0 {
		res, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, project, version)
		if err != nil {
			return Response{}, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return Response{}, errors.New("stale project version")
		}
		newVersion = version + 1
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: project, State: "GROUP_ASSIGNED", Version: newVersion, GroupID: targetGID, Self: publicMember(self)}, nil
}

func (s *Store) projectTierTx(project string, r Request, self Member) (Response, error) {
	mode := strings.ToLower(strings.TrimSpace(r.TierMode))
	if mode != "flat" && mode != "two_tier" {
		return Response{}, groupErr("group_invalid_field", "", "", "tier_mode must be flat or two_tier")
	}
	policy := strings.ToLower(strings.TrimSpace(r.CrossGroupPolicy))
	if policy != "" && policy != "via_lead" && policy != "allow" {
		return Response{}, groupErr("group_invalid_field", "", "", "cross_group_policy must be via_lead or allow")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var version int64
	var curMode, curPolicy string
	if err := tx.QueryRow(`SELECT version,tier_mode,cross_group_policy FROM projects WHERE id=?`, project).Scan(&version, &curMode, &curPolicy); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("project not found")
		}
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	if policy == "" {
		policy = curPolicy
	}
	if mode == curMode && policy == curPolicy {
		return Response{Project: project, State: "TIER_UPDATED", Version: version, TierMode: mode, CrossGroupPolicy: policy, Self: publicMember(self)}, nil
	}
	res, err := tx.Exec(`UPDATE projects SET tier_mode=?,cross_group_policy=?,version=version+1 WHERE id=? AND version=?`, mode, policy, project, version)
	if err != nil {
		return Response{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Response{}, errors.New("stale project version")
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: project, State: "TIER_UPDATED", Version: version + 1, TierMode: mode, CrossGroupPolicy: policy, Self: publicMember(self)}, nil
}

// AdminGroupNotify enqueues (or coalesces an existing QUEUED) read-only system
// notification from the local dashboard to one or more READY non-HANDOFF
// members so they sync tier-2 group changes automatically without copy-paste.
func (s *Store) AdminGroupNotify(r Request) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project := strings.TrimSpace(r.Project)
	if !uuidNative.MatchString(project) {
		return Response{}, errors.New("invalid project ID")
	}
	text := strings.TrimSpace(r.Text)
	if text == "" {
		return Response{}, errors.New("notification text is required")
	}
	if len(text) > 2048 {
		return Response{}, errors.New("notification text exceeds 2048 bytes")
	}
	seen := make(map[string]bool)
	var aliases []string
	for _, raw := range strings.Split(r.MemberAliases, ",") {
		a := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		aliases = append(aliases, a)
	}
	if len(aliases) == 0 {
		return Response{Project: project}, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM projects WHERE id=?)`, project).Scan(&exists); err != nil {
		return Response{}, err
	}
	if !exists {
		return Response{}, errors.New("project not found")
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	sum := sha256.Sum256([]byte(text))
	digest := hex.EncodeToString(sum[:])
	now := time.Now().Unix()
	var out []Message
	for _, alias := range aliases {
		var memberID, platform string
		qErr := tx.QueryRow(`SELECT m.id,m.platform FROM members m
			WHERE m.project=? AND lower(m.alias)=? AND m.state='READY' AND m.native NOT LIKE 'retired:%'
			AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))
			LIMIT 1`, project, alias).Scan(&memberID, &platform)
		if errors.Is(qErr, sql.ErrNoRows) {
			continue
		}
		if qErr != nil {
			return Response{}, qErr
		}
		route := "center"
		if spec, ok := LookupPlatform(platform); ok && spec.DefaultRoute != "" {
			route = spec.DefaultRoute
		}
		var existingID string
		var existingSeq int64
		cErr := tx.QueryRow(`SELECT id,seq FROM mail_messages
			WHERE project=? AND sender_id=? AND target_id=? AND state='QUEUED' AND consumed_at=0
			ORDER BY seq DESC LIMIT 1`, project, SystemDashboardSenderID, memberID).Scan(&existingID, &existingSeq)
		if cErr == nil && existingID != "" {
			if _, err := tx.Exec(`UPDATE mail_messages SET text=?,digest=?,updated_at=? WHERE id=? AND state='QUEUED' AND consumed_at=0`, text, digest, now, existingID); err != nil {
				return Response{}, err
			}
			out = append(out, Message{
				ID: existingID, Seq: existingSeq, From: SystemDashboardSenderAlias, To: alias,
				Route: route, State: "QUEUED", MsgType: "notification", UpdatedAt: now,
			})
			continue
		}
		if cErr != nil && !errors.Is(cErr, sql.ErrNoRows) {
			return Response{}, cErr
		}
		var nextSeq int64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq),0)+1 FROM mail_messages WHERE project=?`, project).Scan(&nextSeq); err != nil {
			return Response{}, err
		}
		msgID := uid()
		reqID := "dashboard-sync-" + msgID
		if _, err := tx.Exec(`INSERT INTO mail_messages(
			id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at,msg_type
		) VALUES(?,?,?,?,?,?,?,?,?,?,'','QUEUED',?,?,'notification')`,
			msgID, project, nextSeq, SystemDashboardSenderID, memberID, reqID, "@"+alias, route, digest, text, now, now); err != nil {
			return Response{}, err
		}
		if err := recordMailEventTx(tx, MailEvent{
			MessageID: msgID, Project: project, From: SystemDashboardSenderAlias, To: alias,
			Event: "QUEUED", ToState: "QUEUED", BodyDigest: digest, At: now,
		}); err != nil {
			return Response{}, err
		}
		out = append(out, Message{
			ID: msgID, Seq: nextSeq, From: SystemDashboardSenderAlias, To: alias,
			Route: route, State: "QUEUED", MsgType: "notification", CreatedAt: now, UpdatedAt: now,
		})
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: project, Messages: out}, nil
}
