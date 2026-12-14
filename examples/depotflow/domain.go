package main

import (
	"database/sql"
	"errors"
	"strings"
)

// applyChange applies one inventory or transfer state change inside the
// caller's transaction. The ledger owns idempotency and event recording.
func applyChange(tx *sql.Tx, c Command) (response any, filled Command, status int, err error) {
	filled = c
	switch c.Kind {
	case "receipt":
		_, err = tx.Exec(`INSERT INTO stock(src,sku,on_hand,reserved) VALUES(?,?,?,0)
			ON CONFLICT(src,sku) DO UPDATE SET on_hand=on_hand+excluded.on_hand`, c.Src, c.SKU, c.Qty)
		if err != nil {
			return nil, filled, 500, err
		}
		var onHand, reserved int
		err = tx.QueryRow(`SELECT on_hand,reserved FROM stock WHERE src=? AND sku=?`, c.Src, c.SKU).Scan(&onHand, &reserved)
		if err != nil {
			return nil, filled, 500, err
		}
		return map[string]any{"src": c.Src, "sku": c.SKU, "on_hand": onHand, "reserved": reserved, "available": onHand - reserved}, filled, 200, nil
	case "reserve":
		if c.Src == c.Dst {
			return nil, filled, 409, errors.New("source and destination must differ")
		}
		_, err = tx.Exec(`INSERT INTO transfers(id,src,dst,sku,qty,state) VALUES(?,?,?,?,?,'reserved')`, c.ID, c.Src, c.Dst, c.SKU, c.Qty)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique constraint") || strings.Contains(strings.ToLower(err.Error()), "primary key") {
				return nil, filled, 409, errors.New("transfer already exists")
			}
			return nil, filled, 500, err
		}
		res, err := tx.Exec(`UPDATE stock SET reserved=reserved+? WHERE src=? AND sku=? AND on_hand-reserved>=?`, c.Qty, c.Src, c.SKU, c.Qty)
		if err != nil {
			return nil, filled, 500, err
		}
		n, e := res.RowsAffected()
		if e != nil {
			return nil, filled, 500, e
		}
		if n != 1 {
			return nil, filled, 409, errors.New("insufficient available stock")
		}
		return transferDomainResponse(c, "reserved"), filled, 200, nil
	case "dispatch", "receive", "cancel":
		var src, dst, sku, state string
		var qty int
		err = tx.QueryRow(`SELECT src,dst,sku,qty,state FROM transfers WHERE id=?`, c.ID).Scan(&src, &dst, &sku, &qty, &state)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, filled, 404, errors.New("transfer not found")
		}
		if err != nil {
			return nil, filled, 500, err
		}
		filled.Src, filled.Dst, filled.SKU, filled.Qty = src, dst, sku, qty
		from, to := "", ""
		switch c.Kind {
		case "dispatch":
			from, to = "reserved", "transit"
		case "receive":
			from, to = "transit", "received"
		case "cancel":
			from, to = "reserved", "cancelled"
		}
		if state != from {
			return nil, filled, 409, errors.New("transfer state conflict")
		}
		if c.Kind == "dispatch" || c.Kind == "cancel" {
			var res sql.Result
			var e error
			if c.Kind == "dispatch" {
				res, e = tx.Exec(`UPDATE stock SET reserved=reserved-?,on_hand=on_hand-? WHERE src=? AND sku=? AND reserved>=? AND on_hand>=?`, qty, qty, src, sku, qty, qty)
			} else {
				res, e = tx.Exec(`UPDATE stock SET reserved=reserved-? WHERE src=? AND sku=? AND reserved>=?`, qty, src, sku, qty)
			}
			if e != nil {
				return nil, filled, 500, e
			}
			n, e := res.RowsAffected()
			if e != nil {
				return nil, filled, 500, e
			}
			if n != 1 {
				return nil, filled, 409, errors.New("source stock conflict")
			}
		}
		if c.Kind == "receive" {
			_, err = tx.Exec(`INSERT INTO stock(src,sku,on_hand,reserved) VALUES(?,?,?,0)
				ON CONFLICT(src,sku) DO UPDATE SET on_hand=on_hand+excluded.on_hand`, dst, sku, qty)
			if err != nil {
				return nil, filled, 500, err
			}
		}
		_, err = tx.Exec(`UPDATE transfers SET state=? WHERE id=? AND state=?`, to, c.ID, from)
		if err != nil {
			return nil, filled, 500, err
		}
		return transferDomainResponse(filled, to), filled, 200, nil
	default:
		return nil, filled, 400, errors.New("unsupported change kind")
	}
}

func transferDomainResponse(c Command, state string) map[string]any {
	return map[string]any{"id": c.ID, "src": c.Src, "dst": c.Dst, "sku": c.SKU, "qty": c.Qty, "state": state}
}
