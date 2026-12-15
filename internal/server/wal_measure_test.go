package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestMeasureWALBytes compares the SQLite WAL bytes written per 5 s wave by
// the previous writer (one autocommit per table per wave) and the current
// one (one transaction per minute), on the real schema with two hours of
// history. A few seconds; run with MON_MEASURE_WAL=1 go test -run WAL -v.
func TestMeasureWALBytes(t *testing.T) {
	if os.Getenv("MON_MEASURE_WAL") == "" {
		t.Skip("set MON_MEASURE_WAL=1 to measure")
	}
	for _, ctrs := range []int{0, 10, 50} {
		before := measureWAL(t, ctrs, false)
		after := measureWAL(t, ctrs, true)
		t.Logf("1 host + %2d containers: WAL per 5 s wave %6d B before, %6d B after (%.1fx less); per day %5.0f MB -> %4.0f MB",
			ctrs, before, after, float64(before)/float64(after), float64(before)*17280/1e6, float64(after)*17280/1e6)
	}
}

func measureWAL(t *testing.T, ctrs int, batched bool) int64 {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "wal.db")
	db, err := OpenStore(ctx, Config{SQLitePath: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// One connection, so the pragma holds for every write: the WAL then
	// only grows and its size is the bytes written.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA wal_autocheckpoint=0"); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Hour).Unix()
	wave := func(i int) map[string][]row {
		ts := base + int64(i)*5
		out := map[string][]row{"host_10s": {hostRow("host_10s", "h", ts, 1, 5)}}
		for c := 0; c < ctrs; c++ {
			out["container_10s"] = append(out["container_10s"], ctrRow("container_10s", "h", "c"+string(rune('a'+c%26))+string(rune('a'+c/26)), ts, 1))
		}
		if i%12 == 11 { // a minute ended
			out["host_1m"] = []row{hostRow("host_1m", "h", ts-55, 1, 60)}
			for _, r := range out["container_10s"] {
				out["container_1m"] = append(out["container_1m"], ctrRow("container_1m", "h", r.vals[1].(string), ts-55, 1))
			}
		}
		return out
	}
	const history, measured = 1440, 120 // 2 h, then 10 min
	var batch []row
	for i := 0; i < history; i++ {
		for _, rs := range wave(i) {
			batch = append(batch, rs...)
		}
		if i%120 == 119 {
			if err := db.writeRows(ctx, batch); err != nil {
				t.Fatal(err)
			}
			batch = batch[:0]
		}
	}
	if _, err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	walSize := func() int64 {
		st, err := os.Stat(path + "-wal")
		if err != nil {
			return 0
		}
		return st.Size()
	}
	start := walSize()
	for i := history; i < history+measured; i++ {
		w := wave(i)
		if !batched {
			for _, t2 := range writerTables {
				if len(w[t2]) > 0 {
					if err := db.writeRows(ctx, w[t2]); err != nil {
						t.Fatal(err)
					}
				}
			}
			continue
		}
		for _, rs := range w {
			batch = append(batch, rs...)
		}
		if i%12 == 11 {
			if err := db.writeRows(ctx, batch); err != nil {
				t.Fatal(err)
			}
			batch = batch[:0]
		}
	}
	return (walSize() - start) / measured
}
