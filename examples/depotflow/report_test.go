package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	_ "modernc.org/sqlite"
)

func reportTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`CREATE TABLE stock(src TEXT,sku TEXT,on_hand INTEGER,reserved INTEGER,PRIMARY KEY(src,sku))`,
		`CREATE TABLE transfers(id TEXT PRIMARY KEY,src TEXT,dst TEXT,sku TEXT,qty INTEGER,state TEXT)`,
		`CREATE TABLE events(seq INTEGER PRIMARY KEY AUTOINCREMENT,key TEXT UNIQUE,kind TEXT,id TEXT,src TEXT,dst TEXT,sku TEXT,qty INTEGER)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestReportViewSummary(t *testing.T) {
	db := reportTestDB(t)
	_, err := db.Exec(`INSERT INTO stock VALUES ('A','widget',8,2),('B','widget',3,0);
		INSERT INTO transfers VALUES ('t1','A','C','widget',4,'transit'),('t2','A','B','widget',9,'received')`)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	got, status, err := reportView(tx, Command{Kind: "summary", SKU: "widget"})
	if err != nil || status != 200 {
		t.Fatalf("reportView() = (%v, %d, %v)", got, status, err)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		OnHand     int64            `json:"on_hand"`
		Reserved   int64            `json:"reserved"`
		Available  int64            `json:"available"`
		InTransit  int64            `json:"in_transit"`
		Total      int64            `json:"total"`
		Warehouses []warehouseStock `json:"warehouses"`
	}
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.OnHand != 11 || decoded.Reserved != 2 || decoded.Available != 9 || decoded.InTransit != 4 || decoded.Total != 15 {
		t.Fatalf("unexpected summary: %s", b)
	}
	if len(decoded.Warehouses) != 2 || decoded.Warehouses[0].Src != "A" || decoded.Warehouses[0].Available != 6 {
		t.Fatalf("unexpected warehouses: %s", b)
	}
	_ = tx.Rollback()
}

func TestReportViewEventsLimitAndCount(t *testing.T) {
	db := reportTestDB(t)
	for i := 1; i <= 105; i++ {
		if _, err := db.Exec(`INSERT INTO events(key,kind,id,src,dst,sku,qty) VALUES(?,?,?,?,?,?,?)`,
			fmt.Sprintf("k%d", i), "receipt", "", "A", "", "widget", i); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 3; i++ {
		if _, err := db.Exec(`INSERT INTO events(key,kind,id,src,dst,sku,qty) VALUES(?,?,?,?,?,?,?)`,
			fmt.Sprintf("g%d", i), "receipt", "", "A", "", "gadget", i); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	got, status, err := reportView(tx, Command{Kind: "events"})
	if err != nil || status != 200 {
		t.Fatalf("reportView() = (%v, %d, %v)", got, status, err)
	}
	r := got.(eventsReport)
	if r.Count != 108 || len(r.Events) != 100 || r.Events[0].Seq != 9 || r.Events[99].Seq != 108 {
		t.Fatalf("unexpected events report: %+v", r)
	}
	filtered, status, err := reportView(tx, Command{Kind: "events", SKU: "gadget"})
	if err != nil || status != 200 {
		t.Fatalf("filtered reportView() = (%v, %d, %v)", filtered, status, err)
	}
	fr := filtered.(eventsReport)
	if fr.Count != 3 || len(fr.Events) != 3 || fr.Events[0].SKU != "gadget" || fr.Events[2].SKU != "gadget" {
		t.Fatalf("unexpected filtered events report: %+v", fr)
	}
	_ = tx.Rollback()
}
