package team

import (
	"context"
	"database/sql"
	"errors"
)

// ClaudeChoice contains the local directory fields needed to build a startup
// choice. Native is deliberately excluded from JSON and never returned by the
// command's public output.
type ClaudeChoice struct {
	Project string
	Name    string
	Alias   string
	State   string
	Member  string
	Native  string `json:"-"`
	Peer    string `json:"-"`
}

// ReadClaudeChoices reads only the local project and member directory through
// a read-only connection. Missing member_exits tables are supported for old DBs.
func ReadClaudeChoices(ctx context.Context, path string) ([]ClaudeChoice, error) {
	if path == "" {
		return nil, errors.New("team database path is required")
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
	rows, err := db.QueryContext(bg, `
SELECT p.id,p.name,m.alias,m.id,m.native,m.peer,
	CASE WHEN x.state='HANDOFF' THEN 'HANDOFF' ELSE m.state END
FROM projects p
JOIN members m ON m.project=p.id
LEFT JOIN `+exitSource+` x ON x.member_id=m.id
WHERE m.platform='claude'
	AND m.state IN ('READY','PENDING')
	AND m.native NOT LIKE 'retired:%'
	AND (x.member_id IS NULL OR x.state='HANDOFF')
ORDER BY p.id,m.alias COLLATE BINARY,m.id`,
	)
	if err != nil {
		return nil, err
	}
	choices := make([]ClaudeChoice, 0)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		var item ClaudeChoice
		if err := rows.Scan(&item.Project, &item.Name, &item.Alias, &item.Member, &item.Native, &item.Peer, &item.State); err != nil {
			rows.Close()
			return nil, err
		}
		choices = append(choices, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return choices, nil
}
