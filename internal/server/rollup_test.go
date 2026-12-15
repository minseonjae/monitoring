package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"monitoring/internal/proto"
)

// SQLite always runs; MariaDB runs when MON_TEST_DSN points at a scratch DB.
func TestAggregateAndRollupSQLite(t *testing.T) {
	testAggregateAndRollup(t, Config{SQLitePath: filepath.Join(t.TempDir(), "t.db")})
}

func TestAggregateAndRollupMariaDB(t *testing.T) {
	dsn := os.Getenv("MON_TEST_DSN")
	if dsn == "" {
		t.Skip("MON_TEST_DSN not set")
	}
	testAggregateAndRollup(t, Config{DSN: dsn})
}

func testAggregateAndRollup(t *testing.T, cfg Config) {
	ctx := context.Background()
	db, err := OpenStore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	host := "00000000-test-0000-0000-000000000000"
	defer purgeHost(ctx, db, host)

	// One hour of 1 s samples, an hour ago: CPU ramps 0..99, one container.
	hourStart := time.Now().Truncate(time.Hour).Add(-time.Hour)
	agg := NewAggregator()
	wctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { agg.RunWriter(wctx, db); close(done) }()
	for i := 0; i < 3600; i++ {
		ts := hourStart.Add(time.Duration(i) * time.Second)
		s := proto.Sample{TS: ts.UnixMilli(), CPU: float64(i % 100), MemUsed: 50, NetRx: 1000,
			Containers: []proto.Container{{Name: "web", State: "running", CPU: 10, MemUsed: 1 << 20}}}
		agg.Add(host, &s, 100, 0)
	}
	agg.Sweep(time.Now(), true)
	stop()
	<-done

	var n10, n1m int
	db.QueryRow("SELECT COUNT(*) FROM host_10s WHERE host_id=?", host).Scan(&n10)
	db.QueryRow("SELECT COUNT(*) FROM host_1m WHERE host_id=?", host).Scan(&n1m)
	if n10 != 360 || n1m != 60 {
		t.Fatalf("rows: 10s=%d (want 360) 1m=%d (want 60)", n10, n1m)
	}

	// Twice: the rollup must be idempotent.
	for i := 0; i < 2; i++ {
		if err := RollupHour(ctx, db, hourStart.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	var cpu, cpuMax, mem float64
	if err := db.QueryRow("SELECT cpu, cpu_max, mem FROM host_1h WHERE host_id=? AND ts=?", host, hourStart.Unix()).Scan(&cpu, &cpuMax, &mem); err != nil {
		t.Fatal(err)
	}
	if cpu < 49 || cpu > 50 || cpuMax != 99 || mem != 50 {
		t.Fatalf("1h row: cpu=%v max=%v mem=%v", cpu, cpuMax, mem)
	}
	var ctrCPU float64
	if err := db.QueryRow("SELECT cpu FROM container_1h WHERE host_id=? AND name='web' AND ts=?", host, hourStart.Unix()).Scan(&ctrCPU); err != nil || ctrCPU != 10 {
		t.Fatalf("container 1h: %v %v", ctrCPU, err)
	}

	// After a restart one more sample of the first minute arrives: it is
	// merged into the stored rows (the merge SQL differs per database).
	agg = NewAggregator()
	wctx, stop = context.WithCancel(ctx)
	done = make(chan struct{})
	go func() { agg.RunWriter(wctx, db); close(done) }()
	late := proto.Sample{TS: hourStart.Add(59*time.Second + 500*time.Millisecond).UnixMilli(), CPU: 500, MemUsed: 50}
	agg.Add(host, &late, 100, 0)
	agg.Sweep(time.Now(), true)
	stop()
	<-done
	var n int
	if err := db.QueryRow("SELECT cpu, cpu_max, n FROM host_1m WHERE host_id=? AND ts=?", host, hourStart.Unix()).Scan(&cpu, &cpuMax, &n); err != nil {
		t.Fatal(err)
	}
	if want := (29.5*60 + 500) / 61; n != 61 || cpuMax != 500 || cpu < want-0.01 || cpu > want+0.01 {
		t.Fatalf("merged 1m row: cpu=%v (want %v) max=%v n=%d", cpu, want, cpuMax, n)
	}
}
