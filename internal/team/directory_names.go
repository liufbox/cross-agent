package team

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// DirectoryNameMember carries local-only native identity data for title lookup.
// Native and Peer are deliberately omitted from JSON.
type DirectoryNameMember struct {
	Member Member
	Native string `json:"-"`
	Peer   string `json:"-"`
}

// ReadVerifiedDirectoryNames checks that the service roster still matches the
// local active directory before exposing local title lookup inputs.
func ReadVerifiedDirectoryNames(ctx context.Context, path string, roster Response) ([]DirectoryNameMember, error) {
	changed := errors.New("member directory changed; re-query before sending")
	if path == "" || !uuidNative.MatchString(roster.Project) || roster.Version < 1 ||
		roster.Self.Project != roster.Project || roster.Self.State != "READY" {
		return nil, changed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dsn, err := healthReadOnlyDSN(path)
	if err != nil {
		return nil, err
	}
	// Keep driver calls non-cancellable to avoid modernc.org/sqlite v1.34.5
	// leaking prepared statements (and zombie WAL readers) on ctx expiry.
	bg := context.Background()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := db.PingContext(bg); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(bg, `PRAGMA query_only=ON`); err != nil {
		return nil, err
	}
	exitSource, err := memberExitSource(ctx, db)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(bg, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var version int64
	if err := tx.QueryRowContext(bg, `SELECT version FROM projects WHERE id=?`, roster.Project).Scan(&version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, changed
		}
		return nil, err
	}
	if version != roster.Version {
		return nil, changed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(bg, `SELECT m.id,m.project,m.platform,m.alias,m.state,m.native,m.peer
FROM members m
LEFT JOIN `+exitSource+` x ON x.member_id=m.id
WHERE m.project=? AND m.state='READY' AND m.native NOT LIKE 'retired:%' AND x.member_id IS NULL`, roster.Project)
	if err != nil {
		return nil, err
	}
	current := make(map[string]DirectoryNameMember, len(roster.Members))
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		var item DirectoryNameMember
		if err := rows.Scan(&item.Member.ID, &item.Member.Project, &item.Member.Platform, &item.Member.Alias, &item.Member.State, &item.Native, &item.Peer); err != nil {
			rows.Close()
			return nil, err
		}
		current[item.Member.ID] = item
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(current) != len(roster.Members) {
		return nil, changed
	}
	seen := make(map[string]struct{}, len(roster.Members))
	result := make([]DirectoryNameMember, 0, len(roster.Members))
	for _, listed := range roster.Members {
		if listed.Project != roster.Project || !uuidNative.MatchString(listed.ID) || listed.State != "READY" ||
			listed.Platform == "" || listed.Alias == "" || strings.TrimSpace(listed.Alias) != listed.Alias || strings.Contains(listed.Alias, "@") {
			return nil, changed
		}
		if _, ok := seen[listed.ID]; ok {
			return nil, changed
		}
		seen[listed.ID] = struct{}{}
		item, ok := current[listed.ID]
		if !ok || item.Member.Project != listed.Project || item.Member.Platform != listed.Platform ||
			item.Member.Alias != listed.Alias || item.Member.State != listed.State {
			return nil, changed
		}
		if listed.ID == roster.Self.ID && (listed.Platform != roster.Self.Platform || listed.Alias != roster.Self.Alias || listed.State != roster.Self.State) {
			return nil, changed
		}
		item.Member = listed
		result = append(result, item)
	}
	if _, ok := seen[roster.Self.ID]; !ok {
		return nil, changed
	}
	return result, nil
}

// ReadProjectDirectoryNames returns active READY members of one project for
// local display-only session name lookup without persisting names in team.db.
func ReadProjectDirectoryNames(ctx context.Context, path, projectID string) ([]DirectoryNameMember, error) {
	if path == "" || !uuidNative.MatchString(projectID) {
		return nil, errors.New("invalid project directory lookup input")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dsn, err := healthReadOnlyDSN(path)
	if err != nil {
		return nil, err
	}
	// Keep driver calls non-cancellable to avoid modernc.org/sqlite v1.34.5
	// leaking prepared statements (and zombie WAL readers) on ctx expiry.
	bg := context.Background()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := db.PingContext(bg); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(bg, `PRAGMA query_only=ON`); err != nil {
		return nil, err
	}
	exitSource, err := memberExitSource(ctx, db)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(bg, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(bg, `SELECT m.id,m.project,m.platform,m.alias,m.role,(m.id=p.main_id),m.state,m.native,m.peer
FROM members m
JOIN projects p ON p.id=m.project
LEFT JOIN `+exitSource+` x ON x.member_id=m.id
WHERE m.project=? AND m.state='READY' AND m.native NOT LIKE 'retired:%' AND x.member_id IS NULL`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []DirectoryNameMember
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var item DirectoryNameMember
		var rawRole string
		var main bool
		if err := rows.Scan(&item.Member.ID, &item.Member.Project, &item.Member.Platform, &item.Member.Alias, &rawRole, &main, &item.Member.State, &item.Native, &item.Peer); err != nil {
			return nil, err
		}
		item.Member.Main = main
		item.Member.Role, item.Member.RoleSource = projectRole(rawRole, main)
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
