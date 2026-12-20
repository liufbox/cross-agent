package team

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type HealthProject struct {
	Project              string           `json:"project"`
	Name                 string           `json:"name"`
	Ready                int64            `json:"ready"`
	Joining              int64            `json:"joining"`
	Handoff              int64            `json:"handoff"`
	Queued               int64            `json:"queued"`
	QueuedOver120        int64            `json:"queued_over_120s,omitempty"`
	Stalled              int64            `json:"stalled"`
	Unconfirmed          int64            `json:"unconfirmed"`
	Unknown              int64            `json:"unknown"`
	AwaitingConsumption  int64            `json:"awaiting_consumption"`
	OldestQueuedSeconds   int64            `json:"oldest_queued_seconds"`
	StalledInFlight       int64            `json:"stalled_in_flight,omitempty"`
	OldestInFlightSeconds int64            `json:"oldest_in_flight_seconds,omitempty"`
	HighDuplicateAcks     int64            `json:"high_duplicate_acks,omitempty"`
	MaxDuplicateAcks      int64            `json:"max_duplicate_acks,omitempty"`
	RoleReminders         int64            `json:"role_reminders"`
	Anomalies            []AnomalySummary `json:"anomalies"`
	anomalyIDs           []HealthAnomalyID
	AnomalyDetailLimited bool `json:"anomaly_detail_limited"`
}

const departedTargetExclusionSQL = ` AND NOT EXISTS (SELECT 1 FROM member_exits departed WHERE departed.member_id=mail_messages.target_id AND departed.state IN ('LEFT','WITHDRAWN'))`

const healthActiveCountsSQL = `
SELECT
	COALESCE(SUM(CASE WHEN route IN ('center','agy_sidecar') AND state='QUEUED' THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN route IN ('center','agy_sidecar') AND state='QUEUED' AND created_at<?1 THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN route='center' AND state='QUEUED' AND created_at<?1 THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN state IN ('CLAIMED','ATTEMPTED') AND claim_until>0 AND claim_until<=?2 THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN state='UNKNOWN' THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN state='ACKED' THEN 1 ELSE 0 END),0),
	COALESCE(MIN(CASE WHEN route IN ('center','agy_sidecar') AND state='QUEUED' THEN created_at END),0)
FROM mail_messages INDEXED BY mail_status_active
WHERE project=?3 AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED'` + departedTargetExclusionSQL

// ReadHealth reads only counts and timestamps from a project database. It does
// not use Store.Open because the monitor must never initialize or mutate state.
func ReadHealth(ctx context.Context, path string, now time.Time) ([]HealthProject, error) {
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
	// modernc.org/sqlite v1.34.5 leaks prepared statements (leaving zombie
	// connections holding WAL read locks) if a cancellable ctx expires in
	// stmt.query after newRows(). Check ctx manually and keep driver calls
	// non-cancellable.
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
	if _, err := db.ExecContext(bg, `PRAGMA busy_timeout=2500`); err != nil {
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
	roleUpdatedAt, err := memberRoleUpdatedAtColumn(ctx, tx)
	if err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(bg, `SELECT id,name FROM projects ORDER BY id`)
	if err != nil {
		return nil, err
	}
	projects := make([]HealthProject, 0)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		var project HealthProject
		if err := rows.Scan(&project.Project, &project.Name); err != nil {
			rows.Close()
			return nil, err
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	exitSource, err := memberExitSource(ctx, tx)
	if err != nil {
		return nil, err
	}
	nowUnix := now.Unix()
	unknownAt, err := anomalyUnknownAtExpression(ctx, tx)
	if err != nil {
		return nil, err
	}
	var hasDuplicateAcks bool
	if err := tx.QueryRowContext(bg, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('mail_messages') WHERE name='duplicate_acks')`).Scan(&hasDuplicateAcks); err != nil {
		return nil, err
	}
	for i := range projects {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		project := &projects[i]
		if err := tx.QueryRowContext(bg, `
SELECT
	COALESCE(SUM(CASE WHEN m.state='READY' AND x.state IS NULL THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN m.state='PENDING' AND x.state IS NULL THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN x.state='HANDOFF' THEN 1 ELSE 0 END),0)
FROM members m LEFT JOIN `+exitSource+` x ON x.member_id=m.id WHERE m.project=?`, project.Project).Scan(&project.Ready, &project.Joining, &project.Handoff); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		roleRows, err := tx.QueryContext(bg, `
SELECT m.role,(m.id=p.main_id),`+roleUpdatedAt+`
FROM members m JOIN projects p ON p.id=m.project
LEFT JOIN `+exitSource+` x ON x.member_id=m.id
			WHERE m.project=? AND m.state='READY' AND x.state IS NULL`, project.Project)
		if err != nil {
			return nil, err
		}
		for roleRows.Next() {
			if err := ctx.Err(); err != nil {
				roleRows.Close()
				return nil, err
			}
			var rawRole string
			var main bool
			var updatedAt int64
			if err := roleRows.Scan(&rawRole, &main, &updatedAt); err != nil {
				roleRows.Close()
				return nil, err
			}
			if roleNeedsAttention(rawRole, main, updatedAt, nowUnix) {
				project.RoleReminders++
			}
		}
		if err := roleRows.Err(); err != nil {
			roleRows.Close()
			return nil, err
		}
		if err := roleRows.Close(); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var oldestCreated int64
		activeCountsSQL := healthActiveCountsSQL
		if exitSource != "member_exits" {
			activeCountsSQL = strings.TrimSuffix(activeCountsSQL, departedTargetExclusionSQL)
		}
		if err := tx.QueryRowContext(bg, activeCountsSQL, nowUnix-120, nowUnix, project.Project).Scan(
			&project.Queued,
			&project.QueuedOver120,
			&project.Stalled,
			&project.Unconfirmed,
			&project.Unknown,
			&project.AwaitingConsumption,
			&oldestCreated,
		); err != nil {
			return nil, err
		}
		if project.Queued > 0 && oldestCreated > 0 && nowUnix > oldestCreated {
			project.OldestQueuedSeconds = nowUnix - oldestCreated
		}
		inFlightSQL := `SELECT COUNT(*),COALESCE(MIN(updated_at),0) FROM mail_messages INDEXED BY mail_status_active WHERE project=? AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state='ATTEMPTED' AND updated_at>0 AND updated_at<? AND (claim_until=0 OR claim_until>?)`
		if exitSource == "member_exits" {
			inFlightSQL += departedTargetExclusionSQL
		}
		var oldestInFlight int64
		if err := tx.QueryRowContext(bg, inFlightSQL, project.Project, nowUnix-120, nowUnix).Scan(&project.StalledInFlight, &oldestInFlight); err != nil {
			return nil, err
		}
		if project.StalledInFlight > 0 && oldestInFlight > 0 && nowUnix > oldestInFlight {
			project.OldestInFlightSeconds = nowUnix - oldestInFlight
		}
		if hasDuplicateAcks {
			dupSQL := `SELECT COUNT(*),COALESCE(MAX(duplicate_acks),0) FROM mail_messages INDEXED BY mail_status_active WHERE project=? AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED' AND duplicate_acks>=5`
			if exitSource == "member_exits" {
				dupSQL += departedTargetExclusionSQL
			}
			if err := tx.QueryRowContext(bg, dupSQL, project.Project).Scan(&project.HighDuplicateAcks, &project.MaxDuplicateAcks); err != nil {
				return nil, err
			}
		}
		project.Anomalies, err = readAnomalySummaries(ctx, tx, project.Project, nowUnix, true, unknownAt, exitSource)
		if err != nil {
			return nil, err
		}
		project.anomalyIDs, err = readHealthAnomalyIDs(ctx, tx, project.Project, nowUnix, unknownAt, exitSource)
		if err != nil {
			return nil, err
		}
		project.AnomalyDetailLimited = len(project.anomalyIDs) >= healthAnomalyIDLimit
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return projects, nil
}

// memberRoleUpdatedAtColumn detects the optional R6 column without changing an
// older database. The returned SQL fragment is a fixed identifier or literal.
func memberRoleUpdatedAtColumn(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var found bool
	if err := db.QueryRowContext(context.Background(), `SELECT EXISTS(SELECT 1 FROM pragma_table_info('members') WHERE name='role_updated_at')`).Scan(&found); err != nil {
		return "", err
	}
	if found {
		return "m.role_updated_at", nil
	}
	return "0", nil
}

// The startup check runs before Open upgrades an existing database.
func memberExitSource(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var found bool
	if err := db.QueryRowContext(context.Background(), "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='member_exits')").Scan(&found); err != nil {
		return "", err
	}
	if !found {
		return "(SELECT NULL member_id,NULL state WHERE 0)", nil
	}
	return "member_exits", nil
}

func (s *Store) PingHealth(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var one int
	err := s.db.QueryRowContext(context.Background(), `SELECT 1 FROM projects LIMIT 1`).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func healthReadOnlyDSN(path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p := filepath.ToSlash(filepath.Clean(absPath))
	u := url.URL{Scheme: "file"}
	if runtime.GOOS == "windows" {
		switch {
		case len(p) >= 3 && p[1] == ':' && p[2] == '/':
			u.Path = "/" + p
		case strings.HasPrefix(p, "//"):
			parts := strings.SplitN(strings.TrimPrefix(p, "//"), "/", 2)
			if len(parts) != 2 || parts[0] == "" {
				return "", errors.New("invalid UNC database path")
			}
			u.Host = parts[0]
			u.Path = "/" + parts[1]
		default:
			u.Path = p
		}
	} else {
		u.Path = p
	}
	query := url.Values{}
	query.Set("mode", "ro")
	query.Add("_pragma", "busy_timeout(2500)")
	u.RawQuery = query.Encode()
	return u.String(), nil
}
