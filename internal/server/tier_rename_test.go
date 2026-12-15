package server

import (
	"context"
	"path/filepath"
	"testing"
)

// A database from before the 10 s tier keeps its 5 s rows under the new
// table name, with the retention index renamed too.
func TestMigrateRenames5sTier(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := openSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"CREATE TABLE host_5s (host_id TEXT NOT NULL, ts INTEGER NOT NULL, cpu REAL, cpu_max REAL, mem REAL, mem_max REAL, swap REAL, load1 REAL, temp REAL, temp_max REAL, power REAL, disk_r REAL, disk_w REAL, net_rx REAL, net_tx REAL, n INT NOT NULL DEFAULT 1, PRIMARY KEY (host_id, ts))",
		"CREATE INDEX host_5s_ts ON host_5s (ts)",
		"CREATE TABLE container_5s (host_id TEXT NOT NULL, name TEXT NOT NULL, ts INTEGER NOT NULL, cpu REAL, cpu_max REAL, mem REAL, mem_max REAL, net_rx REAL, net_tx REAL, blk_r REAL, blk_w REAL, n INT NOT NULL DEFAULT 1, PRIMARY KEY (host_id, name, ts))",
		"CREATE INDEX container_5s_ts ON container_5s (ts)",
		"INSERT INTO host_5s (host_id, ts, cpu) VALUES ('h', 1800000005, 42)",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	for range 2 { // and again: idempotent
		db, err = OpenStore(ctx, Config{SQLitePath: path})
		if err != nil {
			t.Fatal(err)
		}
		var cpu float64
		if err := db.QueryRowContext(ctx, "SELECT cpu FROM host_10s WHERE host_id='h' AND ts=1800000005").Scan(&cpu); err != nil || cpu != 42 {
			t.Fatalf("row not carried over: %v %v", cpu, err)
		}
		var names []string
		rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE name LIKE '%5s%'")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var n string
			rows.Scan(&n)
			names = append(names, n)
		}
		rows.Close()
		if len(names) != 0 {
			t.Fatalf("old names left: %v", names)
		}
		for _, idx := range []string{"host_10s_ts", "container_10s_ts"} {
			var n int
			db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&n)
			if n != 1 {
				t.Fatalf("index %s missing", idx)
			}
		}
		db.Close()
	}
}
