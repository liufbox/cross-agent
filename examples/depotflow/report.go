package main

import (
	"database/sql"
)

type reportEvent struct {
	Seq  int64  `json:"seq"`
	Key  string `json:"key"`
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Src  string `json:"src"`
	Dst  string `json:"dst"`
	SKU  string `json:"sku"`
	Qty  int    `json:"qty"`
}

type eventsReport struct {
	Count  int           `json:"count"`
	Events []reportEvent `json:"events"`
}

type warehouseStock struct {
	Src       string `json:"src"`
	SKU       string `json:"sku"`
	OnHand    int64  `json:"on_hand"`
	Reserved  int64  `json:"reserved"`
	Available int64  `json:"available"`
}

type skuSummary struct {
	SKU        string           `json:"sku"`
	OnHand     int64            `json:"on_hand"`
	Reserved   int64            `json:"reserved"`
	Available  int64            `json:"available"`
	InTransit  int64            `json:"in_transit"`
	Total      int64            `json:"total"`
	Warehouses []warehouseStock `json:"warehouses"`
}

func reportView(tx *sql.Tx, c Command) (any, int, error) {
	switch c.Kind {
	case "events":
		var count int
		where := ""
		args := []any{}
		if c.SKU != "" {
			where = " WHERE sku=?"
			args = append(args, c.SKU)
		}
		if err := tx.QueryRow("SELECT COUNT(*) FROM events"+where, args...).Scan(&count); err != nil {
			return nil, 0, err
		}
		query := `SELECT seq,key,kind,id,src,dst,sku,qty FROM
			(SELECT seq,key,kind,id,src,dst,sku,qty FROM events` + where + ` ORDER BY seq DESC LIMIT 100)
			ORDER BY seq`
		rows, err := tx.Query(query, args...)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		events := make([]reportEvent, 0)
		for rows.Next() {
			var e reportEvent
			if err := rows.Scan(&e.Seq, &e.Key, &e.Kind, &e.ID, &e.Src, &e.Dst, &e.SKU, &e.Qty); err != nil {
				return nil, 0, err
			}
			events = append(events, e)
		}
		if err := rows.Err(); err != nil {
			return nil, 0, err
		}
		return eventsReport{Count: count, Events: events}, 200, nil
	case "summary":
		var result skuSummary
		result.SKU = c.SKU
		rows, err := tx.Query("SELECT src,sku,on_hand,reserved FROM stock WHERE sku=? ORDER BY src", c.SKU)
		if err != nil {
			return nil, 0, err
		}
		result.Warehouses = make([]warehouseStock, 0)
		for rows.Next() {
			var w warehouseStock
			if err := rows.Scan(&w.Src, &w.SKU, &w.OnHand, &w.Reserved); err != nil {
				rows.Close()
				return nil, 0, err
			}
			w.Available = w.OnHand - w.Reserved
			result.OnHand += w.OnHand
			result.Reserved += w.Reserved
			result.Warehouses = append(result.Warehouses, w)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, 0, err
		}
		if err := rows.Close(); err != nil {
			return nil, 0, err
		}
		if len(result.Warehouses) == 0 {
			return nil, 404, nil
		}
		if err := tx.QueryRow("SELECT COALESCE(SUM(qty),0) FROM transfers WHERE sku=? AND state='transit'", c.SKU).Scan(&result.InTransit); err != nil {
			return nil, 0, err
		}
		result.Available = result.OnHand - result.Reserved
		result.Total = result.OnHand + result.InTransit
		return result, 200, nil
	default:
		return nil, 400, nil
	}
}
