package team

import (
	"database/sql"
	"errors"
	"strconv"
)

func (s *Store) departures(r Request, me Member) (Response, error) {
	allowed := Request{Op: r.Op, Project: r.Project, Platform: r.Platform, Native: r.Native, Secret: r.Secret, ID: r.ID, Cursor: r.Cursor, Limit: r.Limit}
	if r != allowed {
		return Response{}, errors.New("departures accepts only project, optional member ID, cursor and limit")
	}
	if me.State != "READY" || !me.Main || (r.Project != "" && r.Project != me.Project) {
		return Response{}, errors.New("only the current project main can read departures")
	}
	if r.ID != "" && !uuidNative.MatchString(r.ID) {
		return Response{}, errors.New("departure member ID must be a UUID")
	}
	limit := int64(r.Limit)
	if limit == 0 {
		limit = 20
		if r.ID != "" {
			limit = 50
		}
	}
	if limit < 1 || limit > 100 {
		return Response{}, errors.New("departures limit must be between 1 and 100")
	}
	var offset int64
	if r.Cursor != "" {
		parsed, err := strconv.ParseInt(r.Cursor, 10, 64)
		if err != nil || parsed < 0 {
			return Response{}, errors.New("departures cursor must be a nonnegative offset")
		}
		offset = parsed
	}

	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	currentMainID, err := readyCurrentMainIDTx(tx, me.Project)
	if err != nil || currentMainID != me.ID {
		return Response{}, errors.New("only the current project main can read departures")
	}
	query := `SELECT x.member_id,m.alias,x.project,x.version,x.exit_kind,x.actor_id,COALESCE(a.alias,''),x.started_at,x.ended_at,p.main_id,COALESCE(current_main.alias,''),x.state
	FROM member_exits x
	JOIN members m ON m.id=x.member_id AND m.project=x.project
	JOIN projects p ON p.id=x.project
	LEFT JOIN members a ON a.id=x.actor_id AND a.project=x.project
	LEFT JOIN members current_main ON current_main.id=p.main_id AND current_main.project=x.project
	WHERE x.project=? AND x.state IN ('LEFT','WITHDRAWN')`
	args := []any{me.Project}
	if r.ID != "" {
		query += ` AND x.member_id=?`
		args = append(args, r.ID)
	}
	query += ` ORDER BY x.ended_at DESC,x.member_id`
	if r.ID == "" {
		query += ` LIMIT ? OFFSET ?`
		args = append(args, limit+1, offset)
	}
	rows, err := tx.Query(query, args...)
	if err != nil {
		return Response{}, err
	}
	departures := make([]Departure, 0)
	for rows.Next() {
		var item Departure
		var state string
		if err := rows.Scan(&item.MemberID, &item.Alias, &item.Project, &item.Version, &item.Kind, &item.ActorID, &item.ActorAlias, &item.StartedAt, &item.EndedAt, &item.MainID, &item.MainAlias, &state); err != nil {
			rows.Close()
			return Response{}, err
		}
		if item.Kind == "" {
			item.Kind = "LEGACY_LEFT"
			if state == "WITHDRAWN" {
				item.Kind = "LEGACY_WITHDRAW"
			}
		}
		item.Messages = make([]DepartureMessage, 0)
		departures = append(departures, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Response{}, err
	}
	if err := rows.Close(); err != nil {
		return Response{}, err
	}
	if r.ID != "" && len(departures) == 0 {
		return Response{}, errors.New("departure not found")
	}
	out := Response{Project: me.Project, State: "OK", Departures: make([]Departure, 0)}
	nextOffset := offset
	if r.ID == "" && len(departures) > int(limit) {
		departures = departures[:limit]
		nextOffset += limit
		out.Cursor = strconv.FormatInt(nextOffset, 10)
	}
	for i := range departures {
		item := &departures[i]
		counts, err := unsettledCounts(tx, item.Project, item.MemberID)
		if err != nil {
			return Response{}, err
		}
		item.Incoming, item.Outgoing = counts["incoming"], counts["outgoing"]
		messageLimit := int64(50)
		messageOffset := int64(0)
		if r.ID != "" {
			messageLimit, messageOffset = limit, offset
		}
		messages, err := departureMessages(tx, item.Project, item.MemberID, messageLimit+1, messageOffset)
		if err != nil {
			return Response{}, err
		}
		if len(messages) > int(messageLimit) {
			item.MessagesTruncated = true
			item.MessageCursor = strconv.FormatInt(messageOffset+messageLimit, 10)
			messages = messages[:messageLimit]
		}
		item.Messages = messages
		out.Departures = append(out.Departures, *item)
	}
	if r.ID == "" {
		for _, item := range out.Departures {
			if item.MessagesTruncated {
				out.Warning = "部分退出成员的未结元数据超过 50 条；单成员首次查询省略 --cursor，从 0 开始，再仅用其 message_cursor 续查，勿沿用成员列表 cursor。"
				break
			}
		}
	}
	version, err := currentVersion(tx, me.Project)
	if err != nil {
		return Response{}, err
	}
	out.Version = version
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return out, nil
}

func departureMessages(tx *sql.Tx, project, member string, limit, offset int64) ([]DepartureMessage, error) {
	rows, err := tx.Query(`SELECT x.id,CASE WHEN x.target_id=? THEN 'incoming' ELSE 'outgoing' END,x.state,
	CASE WHEN x.target_id=? THEN x.sender_id ELSE x.target_id END,COALESCE(other.alias,'')
	FROM mail_messages x
	LEFT JOIN members other ON other.id=CASE WHEN x.target_id=? THEN x.sender_id ELSE x.target_id END AND other.project=x.project
	WHERE x.project=? AND (x.target_id=? OR x.sender_id=?) AND x.consumed_at=0 AND x.state<>'CLOSED_UNKNOWN' AND x.state<>'CONSUMED'
	ORDER BY x.seq,x.id LIMIT ? OFFSET ?`, member, member, member, project, member, member, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := make([]DepartureMessage, 0)
	for rows.Next() {
		var item DepartureMessage
		if err := rows.Scan(&item.MessageID, &item.Direction, &item.State, &item.PeerID, &item.PeerAlias); err != nil {
			return nil, err
		}
		messages = append(messages, item)
	}
	return messages, rows.Err()
}
