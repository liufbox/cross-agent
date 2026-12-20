package team

import (
	"context"
	"database/sql"
	"strings"
)

const anomalyRecentSeconds int64 = 24 * 60 * 60
const healthAnomalyIDLimit = 257

// AnomalySummary is the member-level, stage-specific summary shown by health
// and the dashboard. Alias is omitted for dashboard member rows.
type AnomalySummary struct {
	Alias         string `json:"alias,omitempty"`
	Stage         string `json:"stage"`
	Recent        int64  `json:"recent"`
	Historical    int64  `json:"historical"`
	Undated       int64  `json:"undated"`
	OldestSeconds int64  `json:"oldest_seconds"`
	memberID      string
}

// WatchMemberID exposes only the opaque internal member key to the local
// monitor; it is excluded from serialized health and dashboard output.
func (a AnomalySummary) WatchMemberID() string { return a.memberID }

// HealthAnomalyID is retained only in the health result for the in-process
// monitor diff. It intentionally never appears in JSON.
type HealthAnomalyID struct {
	MemberID  string `json:"-"`
	MessageID string `json:"-"`
	Stage     string `json:"-"`
	StartedAt int64  `json:"-"`
}

// AnomalyIDsForWatch returns the bounded, non-serialized identifiers used by
// the local monitor to diff consecutive complete samples.
func (p HealthProject) AnomalyIDsForWatch() []HealthAnomalyID {
	return append([]HealthAnomalyID(nil), p.anomalyIDs...)
}

type anomalyQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const anomalySummarySQL = `
WITH anomalies AS (
 SELECT m.id member_id,m.alias,
        CASE WHEN x.state='QUEUED' THEN 'QUEUED'
             WHEN x.state IN ('CLAIMED','ATTEMPTED') THEN x.state
             ELSE 'UNKNOWN' END stage,
        CASE WHEN x.state='QUEUED' THEN x.created_at+120
             WHEN x.state IN ('CLAIMED','ATTEMPTED') THEN x.claim_until
             ELSE x.unknown_at END started_at
 FROM mail_messages x INDEXED BY mail_status_active
 JOIN members m ON m.id=x.target_id AND m.project=x.project
 WHERE x.project=? AND x.consumed_at=0 AND x.state<>'CLOSED_UNKNOWN'
   AND x.state<>'CONSUMED'
   AND ((x.state='QUEUED' AND x.route='center' AND x.created_at<?)
     OR (x.state IN ('CLAIMED','ATTEMPTED') AND x.claim_until>0 AND x.claim_until<=?)
     OR x.state='UNKNOWN')
   {{departed_filter}}
)
SELECT member_id,alias,stage,
       SUM(CASE WHEN started_at>0 AND started_at>=? THEN 1 ELSE 0 END),
       SUM(CASE WHEN started_at>0 AND started_at<? THEN 1 ELSE 0 END),
       SUM(CASE WHEN started_at<=0 THEN 1 ELSE 0 END),
       MIN(CASE WHEN started_at>0 THEN started_at END)
FROM anomalies GROUP BY member_id,alias,stage ORDER BY member_id,stage`

func anomalyUnknownAtExpression(ctx context.Context, db anomalyQueryer) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	rows, err := db.QueryContext(context.Background(), `PRAGMA table_info(mail_messages)`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var cid, notnull, pk int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notnull, &defaultValue, &pk); err != nil {
			return "", err
		}
		if name == "unknown_at" {
			return "x.unknown_at", nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return "0", nil
}

func readAnomalySummaries(ctx context.Context, db anomalyQueryer, project string, now int64, includeAlias bool, unknownAt, exitSource string) ([]AnomalySummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := anomalySummarySQL
	query = strings.Replace(query, "{{departed_filter}}", anomalyDepartedTargetFilter(exitSource), 1)
	if unknownAt != "x.unknown_at" {
		query = strings.ReplaceAll(query, "x.unknown_at", unknownAt)
	}
	rows, err := db.QueryContext(context.Background(), query, project, now-120, now, now-anomalyRecentSeconds, now-anomalyRecentSeconds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AnomalySummary, 0)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var memberID, alias, stage string
		var minStarted sql.NullInt64
		var item AnomalySummary
		if err := rows.Scan(&memberID, &alias, &stage, &item.Recent, &item.Historical, &item.Undated, &minStarted); err != nil {
			return nil, err
		}
		item.Stage = stage
		if includeAlias {
			item.Alias = alias
		}
		item.memberID = memberID
		if minStarted.Valid && now > minStarted.Int64 {
			item.OldestSeconds = now - minStarted.Int64
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

const anomalyIDsSQL = `
SELECT m.id,x.id,
       CASE WHEN x.state='QUEUED' THEN 'QUEUED'
            WHEN x.state IN ('CLAIMED','ATTEMPTED') THEN x.state ELSE 'UNKNOWN' END,
       CASE WHEN x.state='QUEUED' THEN x.created_at+120
            WHEN x.state IN ('CLAIMED','ATTEMPTED') THEN x.claim_until
            ELSE x.unknown_at END
FROM mail_messages x INDEXED BY mail_status_active
JOIN members m ON m.id=x.target_id AND m.project=x.project
WHERE x.project=? AND x.consumed_at=0 AND x.state<>'CLOSED_UNKNOWN' AND x.state<>'CONSUMED'
 AND ((x.state='QUEUED' AND x.route='center' AND x.created_at<?)
   OR (x.state IN ('CLAIMED','ATTEMPTED') AND x.claim_until>0 AND x.claim_until<=?)
   OR x.state='UNKNOWN')
 {{departed_filter}}
ORDER BY m.id,x.id LIMIT 257`

func anomalyDepartedTargetFilter(exitSource string) string {
	if exitSource != "member_exits" {
		return ""
	}
	return `AND NOT EXISTS (SELECT 1 FROM member_exits departed WHERE departed.member_id=x.target_id AND departed.state IN ('LEFT','WITHDRAWN'))`
}

func readHealthAnomalyIDs(ctx context.Context, db anomalyQueryer, project string, now int64, unknownAt, exitSource string) ([]HealthAnomalyID, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := anomalyIDsSQL
	query = strings.Replace(query, "{{departed_filter}}", anomalyDepartedTargetFilter(exitSource), 1)
	if unknownAt != "x.unknown_at" {
		query = strings.ReplaceAll(query, "x.unknown_at", unknownAt)
	}
	rows, err := db.QueryContext(context.Background(), query, project, now-120, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]HealthAnomalyID, 0)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var id HealthAnomalyID
		if err := rows.Scan(&id.MemberID, &id.MessageID, &id.Stage, &id.StartedAt); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
