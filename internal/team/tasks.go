package team

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	taskIDPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
	taskAutoIDPattern = regexp.MustCompile(`^T-([0-9]+)$`)
)

const (
	maxTaskTitleRunes   = 160
	maxTaskSpecRefRunes = 256
	maxTaskDeps         = 32
	maxTaskEventsShow   = 20
	maxTaskMessagesShow = 50
)

// TaskError wraps a stable public error code for task operations so the HTTP
// boundary and CLI return specific, actionable errors.
type TaskError struct {
	Code string
	Msg  string
}

func (e *TaskError) Error() string { return e.Msg }

func taskErr(code, msg string) error {
	return &TaskError{Code: code, Msg: msg}
}

// TaskErrorCode returns the stable public error code when err is a TaskError.
func TaskErrorCode(err error) string {
	var te *TaskError
	if errors.As(err, &te) && te != nil {
		return te.Code
	}
	return ""
}

// ValidTaskState reports whether s is one of the 6 authoritative business states.
func ValidTaskState(s string) bool {
	switch s {
	case "TODO", "IN_PROGRESS", "BLOCKED", "IN_REVIEW", "DONE", "CANCELLED":
		return true
	default:
		return false
	}
}

func ensureTaskTrackerColumn(db *sql.DB) error {
	var exists bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('members') WHERE name='task_tracker')`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := db.Exec(`ALTER TABLE members ADD COLUMN task_tracker INTEGER NOT NULL DEFAULT 0`)
	return err
}

func initTasksSchema(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS tasks (
	project TEXT NOT NULL,
	task_id TEXT NOT NULL,
	group_id TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL,
	state TEXT NOT NULL CHECK(state IN ('TODO','IN_PROGRESS','BLOCKED','IN_REVIEW','DONE','CANCELLED')),
	owner_id TEXT NOT NULL DEFAULT '',
	reviewer_id TEXT NOT NULL DEFAULT '',
	deps_json TEXT NOT NULL DEFAULT '[]',
	spec_ref TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	version INTEGER NOT NULL DEFAULT 1,
	updated_by TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY(project, task_id)
);
CREATE INDEX IF NOT EXISTS tasks_project_state ON tasks(project, state, task_id);
CREATE TABLE IF NOT EXISTS task_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	project TEXT NOT NULL,
	task_id TEXT NOT NULL,
	actor_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	version INTEGER NOT NULL,
	at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS task_events_project_task ON task_events(project, task_id, id);
`)
	if err != nil {
		return err
	}
	var hasGroupID bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('tasks') WHERE name='group_id')`).Scan(&hasGroupID); err != nil {
		return err
	}
	if !hasGroupID {
		if _, err := db.Exec(`ALTER TABLE tasks ADD COLUMN group_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS tasks_project_group ON tasks(project, group_id, state)`)
	return err
}

func normalizeTaskGroupInput(raw string) (string, error) {
	gid := strings.ToLower(strings.TrimSpace(raw))
	if gid == "" || gid == "none" {
		return "", nil
	}
	if !validGroupID(gid) {
		return "", taskErr("task_invalid_field", fmt.Sprintf("invalid task group_id %q", raw))
	}
	return gid, nil
}

func ensureTaskGroupExistsTx(tx *sql.Tx, project, groupID string) error {
	if groupID == "" {
		return nil
	}
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM groups WHERE project=? AND group_id=?)`, project, groupID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return groupErr("group_not_found", groupID, "", fmt.Sprintf("group @group:%s was not found in this project", groupID))
	}
	return nil
}

func lookupActiveLeadGroupTx(q sqlQuerier, project, memberID string) (string, error) {
	if project == "" || memberID == "" {
		return "", nil
	}
	var groupID string
	err := q.QueryRow(`SELECT g.group_id FROM groups g
		JOIN members m ON m.id=g.lead_member_id AND m.project=g.project
		WHERE g.project=? AND g.lead_member_id=?
		AND m.state='READY' AND m.native NOT LIKE 'retired:%'
		AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))
		LIMIT 1`, project, memberID).Scan(&groupID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return groupID, nil
}

func memberBelongsToGroupTx(tx *sql.Tx, project, memberID, groupID string) (bool, error) {
	if memberID == "" || groupID == "" {
		return false, nil
	}
	var memberGroup string
	err := tx.QueryRow(`SELECT group_id FROM members WHERE project=? AND id=?`, project, memberID).Scan(&memberGroup)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return memberGroup == groupID, nil
}

type taskMemberInfo struct {
	alias    string
	departed bool
}

type taskRow struct {
	taskID     string
	project    string
	groupID    string
	title      string
	state      string
	ownerID    string
	reviewerID string
	depsJSON   string
	specRef    string
	summary    string
	version    int64
	updatedBy  string
	createdAt  int64
	updatedAt  int64
}

type sqlQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func loadProjectTaskMembers(q sqlQuerier, project, exitSource string) (map[string]taskMemberInfo, error) {
	query := `SELECT id, alias, native, '' FROM members WHERE project=?`
	if exitSource == "member_exits" {
		query = `SELECT m.id, m.alias, m.native, COALESCE(x.state,'') FROM members m LEFT JOIN member_exits x ON x.member_id=m.id WHERE m.project=?`
	}
	rows, err := q.Query(query, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]taskMemberInfo)
	for rows.Next() {
		var id, alias, native, exitState string
		if err := rows.Scan(&id, &alias, &native, &exitState); err != nil {
			return nil, err
		}
		departed := strings.HasPrefix(native, "retired:") || exitState == "LEFT" || exitState == "WITHDRAWN"
		out[id] = taskMemberInfo{alias: alias, departed: departed}
	}
	return out, rows.Err()
}

func decodeTaskDeps(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return nil
	}
	var deps []string
	if err := json.Unmarshal([]byte(raw), &deps); err != nil {
		return nil
	}
	if len(deps) == 0 {
		return nil
	}
	return deps
}

func encodeTaskDeps(deps []string) string {
	if len(deps) == 0 {
		return "[]"
	}
	data, err := json.Marshal(deps)
	if err != nil {
		return "[]"
	}
	return string(data)
}

func hydrateTask(row taskRow, states map[string]string, members map[string]taskMemberInfo) Task {
	deps := decodeTaskDeps(row.depsJSON)
	var waiting []string
	for _, dep := range deps {
		if st, ok := states[dep]; !ok || st != "DONE" {
			waiting = append(waiting, dep)
		}
	}
	owner := members[row.ownerID]
	reviewer := members[row.reviewerID]
	updatedBy := members[row.updatedBy]
	t := Task{
		TaskID:           row.taskID,
		Project:          row.project,
		GroupID:          row.groupID,
		Title:            row.title,
		State:            row.state,
		Ready:            row.state == "TODO" && len(waiting) == 0,
		WaitingDeps:      waiting,
		OwnerAlias:       owner.alias,
		OwnerDeparted:    row.ownerID != "" && owner.departed,
		ReviewerAlias:    reviewer.alias,
		ReviewerDeparted: row.reviewerID != "" && reviewer.departed,
		Deps:             deps,
		SpecRef:          row.specRef,
		Summary:          row.summary,
		Version:          row.version,
		UpdatedByAlias:   updatedBy.alias,
		CreatedAt:        row.createdAt,
		UpdatedAt:        row.updatedAt,
	}
	return t
}

func loadProjectTaskRows(q sqlQuerier, project string) ([]taskRow, map[string]string, error) {
	rows, err := q.Query(`SELECT task_id,project,group_id,title,state,owner_id,reviewer_id,deps_json,spec_ref,summary,version,updated_by,created_at,updated_at FROM tasks WHERE project=? ORDER BY task_id ASC`, project)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var list []taskRow
	states := make(map[string]string)
	for rows.Next() {
		var r taskRow
		if err := rows.Scan(&r.taskID, &r.project, &r.groupID, &r.title, &r.state, &r.ownerID, &r.reviewerID, &r.depsJSON, &r.specRef, &r.summary, &r.version, &r.updatedBy, &r.createdAt, &r.updatedAt); err != nil {
			return nil, nil, err
		}
		list = append(list, r)
		states[r.taskID] = r.state
	}
	return list, states, rows.Err()
}

func cleanTaskSingleLine(value string, maxRunes int) (string, error) {
	if !utf8.ValidString(value) {
		return "", taskErr("task_invalid_field", "field must be valid UTF-8")
	}
	s := strings.TrimSpace(auditControlCharsRex.ReplaceAllString(value, " "))
	if len([]rune(s)) > maxRunes {
		return "", taskErr("task_invalid_field", fmt.Sprintf("field exceeds %d characters", maxRunes))
	}
	return s, nil
}

func resolveTaskMemberTx(tx *sql.Tx, project, raw string, allowMaster bool) (string, string, error) {
	addr := strings.TrimSpace(raw)
	if addr == "" {
		return "", "", nil
	}
	canonical, err := normalizeDynamicMasterAddress(addr)
	if err != nil {
		return "", "", taskErr("task_target_not_ready", err.Error())
	}
	addr = canonical
	if !strings.HasPrefix(addr, "@") || len(addr) < 2 {
		return "", "", taskErr("task_target_not_ready", "member target must be @alias")
	}
	if addr == "@master" {
		if !allowMaster {
			return "", "", taskErr("task_target_not_ready", "target must be a personal @alias, not @master")
		}
		var mainID string
		if err := tx.QueryRow(`SELECT main_id FROM projects WHERE id=?`, project).Scan(&mainID); err != nil || mainID == "" {
			return "", "", taskErr("task_target_not_ready", "project has no active master")
		}
		var id, alias string
		err = tx.QueryRow(`SELECT id,alias FROM members WHERE project=? AND id=? AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))`, project, mainID).Scan(&id, &alias)
		if err != nil {
			return "", "", taskErr("task_target_not_ready", "target @master is not READY")
		}
		return id, alias, nil
	}
	alias := strings.TrimPrefix(addr, "@")
	if !safeAlias.MatchString(alias) {
		return "", "", taskErr("task_target_not_ready", "invalid member alias")
	}
	var id, storedAlias string
	err = tx.QueryRow(`SELECT id,alias FROM members WHERE project=? AND alias=? AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))`, project, alias).Scan(&id, &storedAlias)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", taskErr("task_target_not_ready", fmt.Sprintf("member @%s is not READY in this project", alias))
	}
	if err != nil {
		return "", "", err
	}
	return id, storedAlias, nil
}

func resolveTaskByIDCaseInsensitiveTx(tx *sql.Tx, project, rawID string) (string, error) {
	id := strings.TrimSpace(rawID)
	if id == "" || !taskIDPattern.MatchString(id) {
		return "", taskErr("task_not_found", fmt.Sprintf("task %q not found in this project", rawID))
	}
	var stored string
	err := tx.QueryRow(`SELECT task_id FROM tasks WHERE project=? AND lower(task_id)=lower(?) LIMIT 1`, project, id).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return "", taskErr("task_not_found", fmt.Sprintf("task %q not found in this project", rawID))
	}
	if err != nil {
		return "", err
	}
	return stored, nil
}

func nextAutoTaskIDTx(tx *sql.Tx, project string) (string, error) {
	rows, err := tx.Query(`SELECT task_id FROM tasks WHERE project=?`, project)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var maxNum int64
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		m := taskAutoIDPattern.FindStringSubmatch(id)
		if len(m) != 2 {
			continue
		}
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || n < 0 {
			continue
		}
		if n > maxNum {
			maxNum = n
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if maxNum == 1<<62 {
		return "", taskErr("task_invalid_field", "auto task ID range exhausted; specify --id explicitly")
	}
	return fmt.Sprintf("T-%03d", maxNum+1), nil
}

func parseAndValidateDepsTx(tx *sql.Tx, project, selfID, rawDeps string) ([]string, error) {
	trimmed := strings.TrimSpace(rawDeps)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	seen := make(map[string]bool)
	var deps []string
	for _, p := range parts {
		tok := strings.TrimSpace(p)
		if tok == "" {
			continue
		}
		if !taskIDPattern.MatchString(tok) {
			return nil, taskErr("task_invalid_dep", fmt.Sprintf("invalid dependency task ID %q", tok))
		}
		if strings.EqualFold(tok, selfID) {
			return nil, taskErr("task_cycle", fmt.Sprintf("task %s cannot depend on itself", selfID))
		}
		var canonical string
		err := tx.QueryRow(`SELECT task_id FROM tasks WHERE project=? AND lower(task_id)=lower(?) LIMIT 1`, project, tok).Scan(&canonical)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, taskErr("task_invalid_dep", fmt.Sprintf("dependency task %q not found in this project", tok))
		}
		if err != nil {
			return nil, err
		}
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		deps = append(deps, canonical)
		if len(deps) > maxTaskDeps {
			return nil, taskErr("task_invalid_dep", fmt.Sprintf("too many dependencies (max %d)", maxTaskDeps))
		}
	}
	if len(deps) == 0 {
		return nil, nil
	}
	// DAG cycle check: starting from each direct dep, ensure selfID is unreachable.
	rows, err := tx.Query(`SELECT task_id, deps_json FROM tasks WHERE project=?`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	adj := make(map[string][]string)
	for rows.Next() {
		var id, depsJSON string
		if err := rows.Scan(&id, &depsJSON); err != nil {
			return nil, err
		}
		adj[id] = decodeTaskDeps(depsJSON)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	visited := make(map[string]bool)
	var dfs func(cur string) bool
	dfs = func(cur string) bool {
		if strings.EqualFold(cur, selfID) {
			return true
		}
		if visited[cur] {
			return false
		}
		visited[cur] = true
		for _, nxt := range adj[cur] {
			if dfs(nxt) {
				return true
			}
		}
		return false
	}
	for _, d := range deps {
		if dfs(d) {
			return nil, taskErr("task_cycle", fmt.Sprintf("dependency on %s introduces a cycle with %s", d, selfID))
		}
	}
	return deps, nil
}

func recordTaskEventTx(tx *sql.Tx, project, taskID, actorID, kind, detail string, version, now int64) error {
	_, err := tx.Exec(`INSERT INTO task_events(project,task_id,actor_id,kind,detail,version,at) VALUES(?,?,?,?,?,?,?)`,
		project, taskID, actorID, kind, SanitizeAuditNote(detail), version, now)
	return err
}

func loadTaskRowTx(tx *sql.Tx, project, rawID string) (taskRow, error) {
	id := strings.TrimSpace(rawID)
	if id == "" || !taskIDPattern.MatchString(id) {
		return taskRow{}, taskErr("task_not_found", fmt.Sprintf("task %q not found in this project", rawID))
	}
	var r taskRow
	err := tx.QueryRow(`SELECT task_id,project,group_id,title,state,owner_id,reviewer_id,deps_json,spec_ref,summary,version,updated_by,created_at,updated_at FROM tasks WHERE project=? AND lower(task_id)=lower(?) LIMIT 1`, project, id).Scan(
		&r.taskID, &r.project, &r.groupID, &r.title, &r.state, &r.ownerID, &r.reviewerID, &r.depsJSON, &r.specRef, &r.summary, &r.version, &r.updatedBy, &r.createdAt, &r.updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return taskRow{}, taskErr("task_not_found", fmt.Sprintf("task %q not found in this project", rawID))
	}
	return r, err
}

func (s *Store) taskOp(r Request, me Member) (Response, error) {
	if me.ID == "" || me.Project == "" || me.State != "READY" {
		return Response{}, taskErr("task_unauthorized", "task operations require an authenticated READY member")
	}
	if r.Project != "" && r.Project != me.Project {
		return Response{}, taskErr("task_unauthorized", "project mismatch")
	}
	if r.Op != "task-tracker" && r.Task == nil {
		return Response{}, taskErr("task_invalid_field", "missing task request payload")
	}
	switch r.Op {
	case "task-create":
		return s.taskCreate(r, me)
	case "task-update":
		return s.taskUpdate(r, me)
	case "task-accept":
		return s.taskAccept(r, me)
	case "task-list":
		return s.taskList(r, me)
	case "task-show":
		return s.taskShow(r, me)
	case "task-tracker":
		return s.taskTracker(r, me)
	default:
		return Response{}, fmt.Errorf("unsupported task operation %q", r.Op)
	}
}

func (s *Store) taskCreate(r Request, me Member) (Response, error) {
	tr := r.Task
	title, err := cleanTaskSingleLine(tr.Title, maxTaskTitleRunes)
	if err != nil {
		return Response{}, err
	}
	if title == "" {
		return Response{}, taskErr("task_invalid_field", "task title is required")
	}
	specRef, err := cleanTaskSingleLine(tr.SpecRef, maxTaskSpecRefRunes)
	if err != nil {
		return Response{}, err
	}
	summary := SanitizeWorkText(tr.Summary, 2048)

	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()

	myLeadGroup, err := lookupActiveLeadGroupTx(tx, me.Project, me.ID)
	if err != nil {
		return Response{}, err
	}
	if !me.Main && !me.TaskTracker && myLeadGroup == "" {
		return Response{}, taskErr("task_unauthorized", "only @master, a task tracker, or a tier-2 group lead can create tasks")
	}
	isPureGroupLead := !me.Main && !me.TaskTracker && myLeadGroup != ""

	var groupID string
	if isPureGroupLead {
		if strings.TrimSpace(tr.GroupID) != "" {
			normGID, gErr := normalizeTaskGroupInput(tr.GroupID)
			if gErr != nil {
				return Response{}, gErr
			}
			if normGID != myLeadGroup {
				return Response{}, taskErr("task_unauthorized", fmt.Sprintf("group lead can only create tasks for their own group @group:%s", myLeadGroup))
			}
		}
		groupID = myLeadGroup
	} else {
		groupID, err = normalizeTaskGroupInput(tr.GroupID)
		if err != nil {
			return Response{}, err
		}
		if err := ensureTaskGroupExistsTx(tx, me.Project, groupID); err != nil {
			return Response{}, err
		}
	}

	taskID := strings.TrimSpace(tr.ID)
	if taskID == "" {
		taskID, err = nextAutoTaskIDTx(tx, me.Project)
		if err != nil {
			return Response{}, err
		}
	} else {
		if !taskIDPattern.MatchString(taskID) {
			return Response{}, taskErr("task_invalid_field", "task ID must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$")
		}
		var dup bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks WHERE project=? AND lower(task_id)=lower(?))`, me.Project, taskID).Scan(&dup); err != nil {
			return Response{}, err
		}
		if dup {
			return Response{}, taskErr("task_duplicate_id", fmt.Sprintf("task ID %q already exists in this project", taskID))
		}
	}
	var ownerID, ownerAlias, reviewerID, reviewerAlias string
	if strings.TrimSpace(tr.Owner) != "" {
		ownerID, ownerAlias, err = resolveTaskMemberTx(tx, me.Project, tr.Owner, true)
		if err != nil {
			return Response{}, err
		}
		if isPureGroupLead {
			inGroup, mErr := memberBelongsToGroupTx(tx, me.Project, ownerID, myLeadGroup)
			if mErr != nil {
				return Response{}, mErr
			}
			if !inGroup {
				return Response{}, taskErr("task_unauthorized", fmt.Sprintf("group lead can only assign task owner within group @group:%s", myLeadGroup))
			}
		}
	}
	if strings.TrimSpace(tr.Reviewer) != "" {
		reviewerID, reviewerAlias, err = resolveTaskMemberTx(tx, me.Project, tr.Reviewer, true)
		if err != nil {
			return Response{}, err
		}
	}
	if isPureGroupLead && ownerID != "" && reviewerID == ownerID {
		return Response{}, taskErr("task_self_accept", "reviewer cannot be the same as owner")
	}
	deps, err := parseAndValidateDepsTx(tx, me.Project, taskID, tr.Deps)
	if err != nil {
		return Response{}, err
	}
	now := time.Now().Unix()
	if _, err := tx.Exec(`INSERT INTO tasks(project,task_id,group_id,title,state,owner_id,reviewer_id,deps_json,spec_ref,summary,version,updated_by,created_at,updated_at) VALUES(?,?,?,?,'TODO',?,?,?,?,?,1,?,?,?)`,
		me.Project, taskID, groupID, title, ownerID, reviewerID, encodeTaskDeps(deps), specRef, summary, me.ID, now, now); err != nil {
		return Response{}, err
	}
	detail := title
	if groupID != "" {
		detail += " group=@group:" + groupID
	}
	if ownerAlias != "" {
		detail += " owner=@" + ownerAlias
	}
	if reviewerAlias != "" {
		detail += " reviewer=@" + reviewerAlias
	}
	if err := recordTaskEventTx(tx, me.Project, taskID, me.ID, "CREATED", detail, 1, now); err != nil {
		return Response{}, err
	}
	_, states, err := loadProjectTaskRows(tx, me.Project)
	if err != nil {
		return Response{}, err
	}
	members, err := loadProjectTaskMembers(tx, me.Project, "member_exits")
	if err != nil {
		return Response{}, err
	}
	row := taskRow{
		taskID: taskID, project: me.Project, groupID: groupID, title: title, state: "TODO",
		ownerID: ownerID, reviewerID: reviewerID, depsJSON: encodeTaskDeps(deps),
		specRef: specRef, summary: summary, version: 1, updatedBy: me.ID,
		createdAt: now, updatedAt: now,
	}
	task := hydrateTask(row, states, members)
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: me.Project, Self: publicMember(me), Task: &task}, nil
}

func (s *Store) taskUpdate(r Request, me Member) (Response, error) {
	tr := r.Task
	if !tr.TitleSet && !tr.StateSet && !tr.OwnerSet && !tr.ReviewerSet && !tr.DepsSet && !tr.SpecRefSet && !tr.SummarySet && !tr.GroupIDSet {
		return Response{}, taskErr("task_invalid_field", "no fields specified for task update")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()

	existing, err := loadTaskRowTx(tx, me.Project, tr.ID)
	if err != nil {
		return Response{}, err
	}
	if tr.Version > 0 && existing.version != tr.Version {
		return Response{}, taskErr("task_version_conflict", fmt.Sprintf("task %s version conflict (current=%d, expected=%d)", existing.taskID, existing.version, tr.Version))
	}

	isTerminal := existing.state == "DONE" || existing.state == "CANCELLED"
	if isTerminal && !me.Main {
		return Response{}, taskErr("task_terminal_state", fmt.Sprintf("task %s is %s; only @master can modify or reopen it", existing.taskID, existing.state))
	}

	nextState := existing.state
	if tr.StateSet {
		nextState = strings.ToUpper(strings.TrimSpace(tr.State))
		if !ValidTaskState(nextState) {
			return Response{}, taskErr("task_invalid_state", fmt.Sprintf("invalid task state %q", tr.State))
		}
		if nextState == "DONE" {
			return Response{}, taskErr("task_invalid_state", "cannot set state to DONE via update; use `agentlink team task accept --pass`")
		}
	}

	myLeadGroup, err := lookupActiveLeadGroupTx(tx, me.Project, me.ID)
	if err != nil {
		return Response{}, err
	}
	isGroupLeadForTask := myLeadGroup != "" && existing.groupID != "" && existing.groupID == myLeadGroup
	isOwner := existing.ownerID != "" && existing.ownerID == me.ID
	switch {
	case me.Main:
		// Master may update all fields except DONE (handled above).
	case isGroupLeadForTask:
		if tr.GroupIDSet {
			return Response{}, taskErr("task_unauthorized", "only @master or a task tracker can change task group_id")
		}
	case me.TaskTracker:
		if tr.OwnerSet || tr.ReviewerSet {
			return Response{}, taskErr("task_unauthorized", "only @master or the group lead can reassign owner or reviewer")
		}
		if tr.StateSet && nextState == "CANCELLED" {
			return Response{}, taskErr("task_unauthorized", "only @master or the group lead can cancel tasks")
		}
	case isOwner:
		if tr.TitleSet || tr.OwnerSet || tr.ReviewerSet || tr.DepsSet || tr.SpecRefSet || tr.GroupIDSet {
			return Response{}, taskErr("task_unauthorized", "task owner can only update state and summary")
		}
		if tr.StateSet && nextState == "CANCELLED" {
			return Response{}, taskErr("task_unauthorized", "only @master or the group lead can cancel tasks")
		}
	default:
		return Response{}, taskErr("task_unauthorized", "not authorized to update this task")
	}

	nextGroupID := existing.groupID
	var groupNote string
	if tr.GroupIDSet {
		nextGroupID, err = normalizeTaskGroupInput(tr.GroupID)
		if err != nil {
			return Response{}, err
		}
		if err := ensureTaskGroupExistsTx(tx, me.Project, nextGroupID); err != nil {
			return Response{}, err
		}
		if nextGroupID != existing.groupID {
			if nextGroupID == "" {
				groupNote = "group=none"
			} else {
				groupNote = "group=@group:" + nextGroupID
			}
		}
	}

	nextTitle := existing.title
	if tr.TitleSet {
		nextTitle, err = cleanTaskSingleLine(tr.Title, maxTaskTitleRunes)
		if err != nil {
			return Response{}, err
		}
		if nextTitle == "" {
			return Response{}, taskErr("task_invalid_field", "task title cannot be empty")
		}
	}
	nextSpecRef := existing.specRef
	if tr.SpecRefSet {
		nextSpecRef, err = cleanTaskSingleLine(tr.SpecRef, maxTaskSpecRefRunes)
		if err != nil {
			return Response{}, err
		}
	}
	nextSummary := existing.summary
	if tr.SummarySet {
		nextSummary = SanitizeWorkText(tr.Summary, 2048)
	}
	nextOwnerID := existing.ownerID
	var ownerNote string
	if tr.OwnerSet {
		if strings.TrimSpace(tr.Owner) == "" {
			nextOwnerID = ""
			ownerNote = "owner=cleared"
		} else {
			var alias string
			nextOwnerID, alias, err = resolveTaskMemberTx(tx, me.Project, tr.Owner, true)
			if err != nil {
				return Response{}, err
			}
			if isGroupLeadForTask && !me.Main {
				inGroup, mErr := memberBelongsToGroupTx(tx, me.Project, nextOwnerID, myLeadGroup)
				if mErr != nil {
					return Response{}, mErr
				}
				if !inGroup {
					return Response{}, taskErr("task_unauthorized", fmt.Sprintf("group lead can only assign task owner within group @group:%s", myLeadGroup))
				}
			}
			ownerNote = "owner=@" + alias
		}
	}
	nextReviewerID := existing.reviewerID
	var reviewerNote string
	if tr.ReviewerSet {
		if strings.TrimSpace(tr.Reviewer) == "" {
			nextReviewerID = ""
			reviewerNote = "reviewer=cleared"
		} else {
			var alias string
			nextReviewerID, alias, err = resolveTaskMemberTx(tx, me.Project, tr.Reviewer, true)
			if err != nil {
				return Response{}, err
			}
			reviewerNote = "reviewer=@" + alias
		}
	}
	if isGroupLeadForTask && !me.Main && (tr.OwnerSet || tr.ReviewerSet) && nextOwnerID != "" && nextReviewerID == nextOwnerID {
		return Response{}, taskErr("task_self_accept", "reviewer cannot be the same as owner")
	}
	nextDepsJSON := existing.depsJSON
	if tr.DepsSet {
		deps, err := parseAndValidateDepsTx(tx, me.Project, existing.taskID, tr.Deps)
		if err != nil {
			return Response{}, err
		}
		nextDepsJSON = encodeTaskDeps(deps)
	}

	now := time.Now().Unix()
	nextVersion := existing.version + 1
	var res sql.Result
	if tr.Version > 0 {
		res, err = tx.Exec(`UPDATE tasks SET group_id=?,title=?,state=?,owner_id=?,reviewer_id=?,deps_json=?,spec_ref=?,summary=?,version=?,updated_by=?,updated_at=? WHERE project=? AND task_id=? AND version=?`,
			nextGroupID, nextTitle, nextState, nextOwnerID, nextReviewerID, nextDepsJSON, nextSpecRef, nextSummary, nextVersion, me.ID, now, me.Project, existing.taskID, tr.Version)
	} else {
		res, err = tx.Exec(`UPDATE tasks SET group_id=?,title=?,state=?,owner_id=?,reviewer_id=?,deps_json=?,spec_ref=?,summary=?,version=?,updated_by=?,updated_at=? WHERE project=? AND task_id=? AND version=?`,
			nextGroupID, nextTitle, nextState, nextOwnerID, nextReviewerID, nextDepsJSON, nextSpecRef, nextSummary, nextVersion, me.ID, now, me.Project, existing.taskID, existing.version)
	}
	if err != nil {
		return Response{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Response{}, taskErr("task_version_conflict", fmt.Sprintf("task %s changed concurrently; retry", existing.taskID))
	}

	kind := "UPDATED"
	var parts []string
	if tr.StateSet && nextState != existing.state {
		kind = "STATE_CHANGED"
		parts = append(parts, existing.state+"->"+nextState)
	}
	if groupNote != "" {
		parts = append(parts, groupNote)
	}
	if ownerNote != "" {
		if kind == "UPDATED" {
			kind = "REASSIGNED"
		}
		parts = append(parts, ownerNote)
	}
	if reviewerNote != "" {
		if kind == "UPDATED" {
			kind = "REASSIGNED"
		}
		parts = append(parts, reviewerNote)
	}
	if tr.TitleSet && nextTitle != existing.title {
		parts = append(parts, "title_updated")
	}
	if tr.DepsSet && nextDepsJSON != existing.depsJSON {
		parts = append(parts, "deps_updated")
	}
	if tr.SpecRefSet && nextSpecRef != existing.specRef {
		parts = append(parts, "spec_ref_updated")
	}
	if tr.SummarySet && nextSummary != existing.summary {
		parts = append(parts, "summary_updated")
	}
	if tr.Note != "" {
		parts = append(parts, tr.Note)
	}
	if err := recordTaskEventTx(tx, me.Project, existing.taskID, me.ID, kind, strings.Join(parts, " "), nextVersion, now); err != nil {
		return Response{}, err
	}

	_, states, err := loadProjectTaskRows(tx, me.Project)
	if err != nil {
		return Response{}, err
	}
	members, err := loadProjectTaskMembers(tx, me.Project, "member_exits")
	if err != nil {
		return Response{}, err
	}
	updated := taskRow{
		taskID: existing.taskID, project: me.Project, groupID: nextGroupID, title: nextTitle, state: nextState,
		ownerID: nextOwnerID, reviewerID: nextReviewerID, depsJSON: nextDepsJSON,
		specRef: nextSpecRef, summary: nextSummary, version: nextVersion, updatedBy: me.ID,
		createdAt: existing.createdAt, updatedAt: now,
	}
	task := hydrateTask(updated, states, members)
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: me.Project, Self: publicMember(me), Task: &task}, nil
}

func (s *Store) taskAccept(r Request, me Member) (Response, error) {
	tr := r.Task
	decision := strings.ToLower(strings.TrimSpace(tr.Decision))
	if decision != "pass" && decision != "reject" {
		return Response{}, taskErr("task_invalid_field", "accept decision must be pass or reject")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()

	existing, err := loadTaskRowTx(tx, me.Project, tr.ID)
	if err != nil {
		return Response{}, err
	}
	if tr.Version > 0 && existing.version != tr.Version {
		return Response{}, taskErr("task_version_conflict", fmt.Sprintf("task %s version conflict (current=%d, expected=%d)", existing.taskID, existing.version, tr.Version))
	}
	if existing.state != "IN_REVIEW" {
		return Response{}, taskErr("task_not_in_review", fmt.Sprintf("task %s must be IN_REVIEW before accept (current=%s)", existing.taskID, existing.state))
	}
	if existing.ownerID != "" && existing.ownerID == me.ID {
		return Response{}, taskErr("task_self_accept", "task owner cannot accept their own task; assign an independent reviewer")
	}
	if existing.reviewerID != "" {
		if me.ID != existing.reviewerID {
			return Response{}, taskErr("task_unauthorized", "only the assigned reviewer can accept this task")
		}
	} else if existing.groupID == "" {
		if !me.Main {
			return Response{}, taskErr("task_unauthorized", "only @master can accept top-level tasks without an assigned reviewer")
		}
	} else if !me.Main {
		myLeadGroup, gErr := lookupActiveLeadGroupTx(tx, me.Project, me.ID)
		if gErr != nil {
			return Response{}, gErr
		}
		if myLeadGroup != existing.groupID {
			return Response{}, taskErr("task_unauthorized", fmt.Sprintf("only @master or lead of group @group:%s can accept this task without an assigned reviewer", existing.groupID))
		}
	}

	nextState := "DONE"
	kind := "ACCEPT_PASS"
	if decision == "reject" {
		nextState = "IN_PROGRESS"
		kind = "ACCEPT_REJECT"
	}
	now := time.Now().Unix()
	nextVersion := existing.version + 1
	res, err := tx.Exec(`UPDATE tasks SET state=?,version=?,updated_by=?,updated_at=? WHERE project=? AND task_id=? AND version=? AND state='IN_REVIEW'`,
		nextState, nextVersion, me.ID, now, me.Project, existing.taskID, existing.version)
	if err != nil {
		return Response{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Response{}, taskErr("task_version_conflict", fmt.Sprintf("task %s changed concurrently; retry", existing.taskID))
	}
	note := SanitizeAuditNote(tr.Note)
	detail := existing.state + "->" + nextState
	if note != "" {
		detail += " " + note
	}
	if err := recordTaskEventTx(tx, me.Project, existing.taskID, me.ID, kind, detail, nextVersion, now); err != nil {
		return Response{}, err
	}
	_, states, err := loadProjectTaskRows(tx, me.Project)
	if err != nil {
		return Response{}, err
	}
	members, err := loadProjectTaskMembers(tx, me.Project, "member_exits")
	if err != nil {
		return Response{}, err
	}
	existing.state = nextState
	existing.version = nextVersion
	existing.updatedBy = me.ID
	existing.updatedAt = now
	task := hydrateTask(existing, states, members)
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: me.Project, Self: publicMember(me), Task: &task}, nil
}

func (s *Store) taskList(r Request, me Member) (Response, error) {
	tr := r.Task
	stateFilter := strings.ToUpper(strings.TrimSpace(tr.State))
	if stateFilter != "" && !ValidTaskState(stateFilter) {
		return Response{}, taskErr("task_invalid_state", fmt.Sprintf("invalid task state filter %q", tr.State))
	}
	groupFilterRaw := strings.TrimSpace(tr.GroupID)
	groupFilterNone := strings.EqualFold(groupFilterRaw, "none") || strings.EqualFold(groupFilterRaw, "unassigned")
	groupFilterID := ""
	if groupFilterRaw != "" && !groupFilterNone {
		var gErr error
		groupFilterID, gErr = normalizeTaskGroupInput(groupFilterRaw)
		if gErr != nil {
			return Response{}, gErr
		}
	}
	ownerFilter := strings.TrimSpace(tr.Owner)
	ownerUnassigned := strings.EqualFold(ownerFilter, "unassigned")
	ownerAlias := ""
	if ownerFilter != "" && !ownerUnassigned {
		if strings.EqualFold(ownerFilter, "@master") {
			ownerFilter = "@master"
		} else {
			ownerAlias = strings.TrimPrefix(ownerFilter, "@")
		}
	}

	list, states, err := loadProjectTaskRows(s.db, me.Project)
	if err != nil {
		return Response{}, err
	}
	members, err := loadProjectTaskMembers(s.db, me.Project, "member_exits")
	if err != nil {
		return Response{}, err
	}
	masterAlias := ""
	if ownerFilter == "@master" {
		_ = s.db.QueryRow(`SELECT COALESCE(m.alias,'') FROM projects p LEFT JOIN members m ON m.id=p.main_id AND m.project=p.id WHERE p.id=?`, me.Project).Scan(&masterAlias)
	}
	tasks := make([]Task, 0, len(list))
	for _, row := range list {
		t := hydrateTask(row, states, members)
		if stateFilter != "" && t.State != stateFilter {
			continue
		}
		if groupFilterNone && t.GroupID != "" {
			continue
		}
		if groupFilterID != "" && t.GroupID != groupFilterID {
			continue
		}
		if tr.ReadyOnly && !t.Ready {
			continue
		}
		if ownerUnassigned && row.ownerID != "" {
			continue
		}
		if ownerFilter == "@master" && (masterAlias == "" || t.OwnerAlias != masterAlias) {
			continue
		}
		if ownerAlias != "" && !strings.EqualFold(t.OwnerAlias, ownerAlias) {
			continue
		}
		tasks = append(tasks, t)
	}
	return Response{Project: me.Project, Self: publicMember(me), Tasks: tasks}, nil
}

func (s *Store) taskShow(r Request, me Member) (Response, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()

	row, err := loadTaskRowTx(tx, me.Project, r.Task.ID)
	if err != nil {
		return Response{}, err
	}
	_, states, err := loadProjectTaskRows(tx, me.Project)
	if err != nil {
		return Response{}, err
	}
	members, err := loadProjectTaskMembers(tx, me.Project, "member_exits")
	if err != nil {
		return Response{}, err
	}
	task := hydrateTask(row, states, members)

	evRows, err := tx.Query(`SELECT id,task_id,actor_id,kind,detail,version,at FROM task_events WHERE project=? AND task_id=? ORDER BY id DESC LIMIT ?`, me.Project, row.taskID, maxTaskEventsShow)
	if err != nil {
		return Response{}, err
	}
	defer evRows.Close()
	var events []TaskEvent
	for evRows.Next() {
		var ev TaskEvent
		var actorID string
		if err := evRows.Scan(&ev.ID, &ev.TaskID, &actorID, &ev.Kind, &ev.Detail, &ev.Version, &ev.At); err != nil {
			return Response{}, err
		}
		ev.ActorAlias = members[actorID].alias
		ev.Detail = SanitizeAuditNote(ev.Detail)
		events = append(events, ev)
	}
	if err := evRows.Err(); err != nil {
		return Response{}, err
	}
	_ = evRows.Close()

	// Metadata-only linked messages: never select text, scope, or acceptance.
	msgRows, err := tx.Query(`SELECT x.id,x.seq,COALESCE(a.alias,''),COALESCE(b.alias,''),CASE WHEN x.consumed_at>0 THEN 'CONSUMED' ELSE x.state END,x.delivery_method,x.created_at,x.updated_at
		FROM mail_messages x
		LEFT JOIN members a ON a.id=x.sender_id AND a.project=x.project
		LEFT JOIN members b ON b.id=x.target_id AND b.project=x.project
		WHERE x.project=? AND x.task_id=?
		ORDER BY x.seq DESC LIMIT ?`, me.Project, row.taskID, maxTaskMessagesShow)
	if err != nil {
		return Response{}, err
	}
	defer msgRows.Close()
	var msgs []TaskMessageRef
	for msgRows.Next() {
		var ref TaskMessageRef
		if err := msgRows.Scan(&ref.MessageID, &ref.Seq, &ref.From, &ref.To, &ref.State, &ref.DeliveryMethod, &ref.CreatedAt, &ref.UpdatedAt); err != nil {
			return Response{}, err
		}
		ref.DeliveryMethod = safeMailDeliveryMethod(ref.DeliveryMethod)
		msgs = append(msgs, ref)
	}
	if err := msgRows.Err(); err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{
		Project:      me.Project,
		Self:         publicMember(me),
		Task:         &task,
		TaskEvents:   events,
		TaskMessages: msgs,
	}, nil
}

func (s *Store) taskTracker(r Request, me Member) (Response, error) {
	if !me.Main {
		return Response{}, taskErr("task_unauthorized", "only @master can grant or revoke task tracker permission")
	}
	enabled := false
	if r.Task != nil {
		enabled = r.Task.Enabled
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()

	targetID, targetAlias, err := resolveTaskMemberTx(tx, me.Project, r.Target, false)
	if err != nil {
		return Response{}, err
	}
	if targetID == "" {
		return Response{}, taskErr("task_target_not_ready", "target @alias is required")
	}
	if _, err := tx.Exec(`UPDATE members SET task_tracker=? WHERE id=? AND project=?`, boolInt(enabled), targetID, me.Project); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=?`, me.Project); err != nil {
		return Response{}, err
	}
	var newVer int64
	if err := tx.QueryRow(`SELECT version FROM projects WHERE id=?`, me.Project).Scan(&newVer); err != nil {
		return Response{}, err
	}
	kind := "TRACKER_REVOKED"
	if enabled {
		kind = "TRACKER_GRANTED"
	}
	if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,?,?,unixepoch(),?)`, me.Project, targetID, kind, targetAlias, newVer); err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	var m Member
	_ = s.db.QueryRow(`SELECT id,project,platform,alias,role,peer,state,role_updated_at,task_tracker FROM members WHERE id=? AND project=?`, targetID, me.Project).Scan(
		&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State, &m.RoleUpdatedAt, &m.TaskTracker,
	)
	m.Main = m.ID == me.ID
	m = applyRoleProjection(m)
	state := "TRACKER_OFF"
	if enabled {
		state = "TRACKER_ON"
	}
	return Response{Project: me.Project, Version: newVer, State: state, Target: "@" + targetAlias, Self: publicMember(me), Members: []Member{publicMember(m)}}, nil
}

func taskSummaryForMemberTx(q sqlQuerier, project string, me Member) (*TaskSummary, error) {
	if me.State != "READY" || project == "" {
		return nil, nil
	}
	rows, err := q.Query(`SELECT task_id,state,deps_json,reviewer_id FROM tasks WHERE project=?`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type lite struct {
		id, state, depsJSON, reviewerID string
	}
	var items []lite
	states := make(map[string]string)
	for rows.Next() {
		var it lite
		if err := rows.Scan(&it.id, &it.state, &it.depsJSON, &it.reviewerID); err != nil {
			return nil, err
		}
		items = append(items, it)
		states[it.id] = it.state
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	sum := &TaskSummary{Total: int64(len(items))}
	for _, it := range items {
		switch it.state {
		case "TODO":
			sum.Todo++
			deps := decodeTaskDeps(it.depsJSON)
			ready := true
			for _, d := range deps {
				if st, ok := states[d]; !ok || st != "DONE" {
					ready = false
					break
				}
			}
			if ready {
				sum.Ready++
			}
		case "IN_PROGRESS":
			sum.InProgress++
		case "BLOCKED":
			sum.Blocked++
		case "IN_REVIEW":
			sum.InReview++
			if it.reviewerID != "" && it.reviewerID == me.ID {
				sum.MyReviewCount++
			}
		case "DONE":
			sum.Done++
		case "CANCELLED":
			sum.Cancelled++
		}
	}
	if !me.Main && !me.TaskTracker && sum.MyReviewCount == 0 {
		myLeadGroup, _ := lookupActiveLeadGroupTx(q, project, me.ID)
		if myLeadGroup == "" {
			return nil, nil
		}
	}
	return sum, nil
}

func memberUnsettledTaskIDsTx(tx *sql.Tx, project, memberID string) ([]string, error) {
	rows, err := tx.Query(`SELECT task_id FROM tasks WHERE project=? AND owner_id=? AND state NOT IN ('DONE','CANCELLED') ORDER BY task_id ASC`, project, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(ids)
	return ids, nil
}
