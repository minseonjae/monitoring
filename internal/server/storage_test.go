package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	_ "modernc.org/sqlite"

	"monitoring/internal/proto"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	db, err := OpenStore(context.Background(), Config{SQLitePath: filepath.Join(t.TempDir(), "s.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// hostRow builds a host_10s/host_1m row with every value set to v.
func hostRow(table, host string, ts int64, v float64, n int64) row {
	r := row{table: table, cols: hostRowCols, vals: []any{host, ts}, at: time.Now().Unix()}
	for range hostRowCols[2 : len(hostRowCols)-1] {
		r.vals = append(r.vals, v)
	}
	r.vals = append(r.vals, n)
	return r
}

func ctrRow(table, host, name string, ts int64, v float64) row {
	r := row{table: table, cols: ctrRowCols, vals: []any{host, name, ts}, at: time.Now().Unix()}
	for range ctrRowCols[3 : len(ctrRowCols)-1] {
		r.vals = append(r.vals, v)
	}
	r.vals = append(r.vals, int64(1))
	return r
}

func count(t *testing.T, db *Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// One flush is one transaction across all tables: if any statement fails,
// nothing of the batch is stored.
func TestWriteRowsOneTransaction(t *testing.T) {
	db := openTestStore(t)
	ctx := context.Background()
	rows := []row{
		hostRow("host_10s", "h", 100, 1, 1),
		hostRow("host_1m", "h", 60, 1, 1),
		ctrRow("container_10s", "h", "web", 100, 1),
		ctrRow("container_1m", "h", "web", 60, 1),
	}
	bad := ctrRow("container_1m", "h", "db", 60, 1)
	bad.vals[0] = nil // host_id NOT NULL
	if err := db.writeRows(ctx, append(rows, bad)); err == nil {
		t.Fatal("bad row accepted")
	}
	for _, tb := range writerTables {
		if n := count(t, db, "SELECT COUNT(*) FROM "+tb); n != 0 {
			t.Fatalf("%s has %d rows after a failed transaction", tb, n)
		}
	}
	if err := db.writeRows(ctx, rows); err != nil {
		t.Fatal(err)
	}
	for _, tb := range writerTables {
		if n := count(t, db, "SELECT COUNT(*) FROM "+tb); n != 1 {
			t.Fatalf("%s: %d rows", tb, n)
		}
	}
}

// More rows than SQLite's bound-variable limit allows in one statement.
func TestWriteRowsSplitsStatements(t *testing.T) {
	db := openTestStore(t)
	n := maxStmtVars/len(hostRowCols) + 500
	rows := make([]row, n)
	for i := range rows {
		rows[i] = hostRow("host_10s", "h", int64(i*5), 1, 1)
	}
	if err := db.writeRows(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	if got := count(t, db, "SELECT COUNT(*) FROM host_10s"); got != n {
		t.Fatalf("%d rows, want %d", got, n)
	}
}

// A bad row is isolated and dropped; the rest of the batch is stored and
// the writer stays healthy.
func TestWriterDropsPoisonRow(t *testing.T) {
	db := openTestStore(t)
	agg := NewAggregator()
	w := &writer{db: db, agg: agg}
	for i := 0; i < 100; i++ {
		w.add(hostRow("host_10s", "h", int64(i*5), 1, 1))
	}
	bad := hostRow("host_10s", "h", 9999, 1, 1)
	bad.vals[0] = nil
	w.rows = append(w.rows[:37], append([]row{bad}, w.rows[37:]...)...)
	w.flush(context.Background(), time.Now())
	if got := count(t, db, "SELECT COUNT(*) FROM host_10s"); got != 100 {
		t.Fatalf("%d rows stored, want 100", got)
	}
	if len(w.rows) != 0 || !w.failingSince.IsZero() || agg.Busy() != 0 {
		t.Fatalf("writer not healthy: %d rows left, failing since %v", len(w.rows), w.failingSince)
	}
}

// While the DB is down rows are kept and retried; after a while pushes are
// told to back off; once the DB is back everything is stored.
func TestWriterKeepsRowsWhileDBDown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "o.db")
	ctx := context.Background()
	db, err := OpenStore(ctx, Config{SQLitePath: path})
	if err != nil {
		t.Fatal(err)
	}
	agg := NewAggregator()
	w := &writer{db: db, agg: agg}
	db.Close() // the outage
	now := time.Now()
	for i := 0; i < 50; i++ {
		w.add(hostRow("host_10s", "h", int64(i*5), 1, 1))
	}
	w.flush(ctx, now)
	if len(w.rows) != 50 || w.failingSince.IsZero() || w.backoff != retryMin {
		t.Fatalf("rows not kept: %d, failing %v, backoff %v", len(w.rows), w.failingSince, w.backoff)
	}
	if agg.Busy() != 0 {
		t.Fatal("busy right after the first failure")
	}
	w.flush(ctx, now.Add(busyAfter))
	if agg.Busy() != busyRetry || w.backoff != 2*retryMin {
		t.Fatalf("busy=%d backoff=%v after %v of failures", agg.Busy(), w.backoff, busyAfter)
	}
	if got := w.next(now); got.Sub(now) != w.backoff {
		t.Fatalf("next try in %v, want the backoff", got.Sub(now))
	}

	db2, err := OpenStore(ctx, Config{SQLitePath: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	w.db = db2
	w.flush(ctx, now.Add(time.Minute))
	if got := count(t, db2, "SELECT COUNT(*) FROM host_10s"); got != 50 {
		t.Fatalf("%d rows after recovery, want 50", got)
	}
	if agg.Busy() != 0 || !w.failingSince.IsZero() || len(w.rows) != 0 {
		t.Fatal("writer did not recover")
	}
}

// Rows that expired while the DB was down are no proof it is back: the
// writer keeps failing (and pushes keep getting 503) until a write works.
func TestWriterEmptyBacklogIsNotRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "e.db")
	ctx := context.Background()
	db, err := OpenStore(ctx, Config{SQLitePath: path})
	if err != nil {
		t.Fatal(err)
	}
	agg := NewAggregator()
	w := &writer{db: db, agg: agg}
	db.Close()
	now := time.Now()
	for i := range 10 {
		r := hostRow("host_10s", "h", int64(i*5), 1, 1)
		r.at = now.Unix()
		w.add(r)
	}
	w.flush(ctx, now)
	w.flush(ctx, now.Add(maxBacklogAge+time.Minute)) // the rows expire
	if len(w.rows) != 0 || agg.Busy() == 0 {
		t.Fatalf("rows %d busy %d, want expired and busy", len(w.rows), agg.Busy())
	}
	w.flush(ctx, now.Add(maxBacklogAge+2*time.Minute))
	if w.failingSince.IsZero() || agg.Busy() == 0 {
		t.Fatal("declared recovered with the DB still down")
	}

	db2, err := OpenStore(ctx, Config{SQLitePath: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	w.db = db2
	w.flush(ctx, now.Add(maxBacklogAge+3*time.Minute))
	if !w.failingSince.IsZero() || agg.Busy() != 0 {
		t.Fatal("not recovered once the DB takes writes")
	}
}

// Rows of a host deleted while they wait are not written after its
// history was purged.
func TestWriterDropsRowsOfDeletedHost(t *testing.T) {
	db := openTestStore(t)
	agg := NewAggregator()
	w := &writer{db: db, agg: agg}
	w.add(hostRow("host_10s", "gone", 5, 1, 1))
	w.add(hostRow("host_10s", "kept", 5, 1, 1))
	agg.Forget("gone")
	w.flush(context.Background(), time.Now())
	if n := count(t, db, "SELECT COUNT(*) FROM host_10s WHERE host_id='gone'"); n != 0 {
		t.Fatal("row of a deleted host written")
	}
	if n := count(t, db, "SELECT COUNT(*) FROM host_10s WHERE host_id='kept'"); n != 1 {
		t.Fatal("row of another host lost")
	}
}

// The retry buffer is bounded by count and by age.
func TestWriterBacklogBounds(t *testing.T) {
	db := openTestStore(t)
	w := &writer{db: db, agg: NewAggregator()}
	for i := 0; i < maxBacklog+10; i++ {
		w.add(row{at: 1})
	}
	if len(w.rows) != maxBacklog || w.lost != 10 {
		t.Fatalf("%d rows kept, %d lost", len(w.rows), w.lost)
	}
	w.rows, w.lost = nil, 0
	old := time.Now().Add(-maxBacklogAge - time.Minute).Unix()
	for i := 0; i < 10; i++ {
		w.add(row{at: old})
	}
	w.add(row{at: time.Now().Unix()})
	w.failingSince = time.Now()
	w.failed(time.Now(), fmt.Errorf("down"))
	if len(w.rows) != 1 || w.lost != 10 {
		t.Fatalf("age limit: %d rows kept, %d lost", len(w.rows), w.lost)
	}
}

func TestNextFlushAligned(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct{ now, want time.Duration }{
		{0, flushOffset},
		{flushOffset, flushOffset + time.Minute},
		{59 * time.Second, time.Minute + flushOffset},
	} {
		if got := nextFlush(base.Add(c.now)).Sub(base); got != c.want {
			t.Fatalf("nextFlush(+%v) = +%v, want +%v", c.now, got, c.want)
		}
	}
}

// fakeClock drives the aggregator's server clock.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func drain(a *Aggregator) []row {
	var out []row
	for {
		select {
		case r := <-a.out:
			out = append(out, r)
		default:
			return out
		}
	}
}

// A bucket stored and then completed by late samples (restart, network
// blip) is merged with the stored row: weighted average, peaks kept,
// a NULL on one side keeps the other.
func TestLateSamplesMergeIntoStoredRow(t *testing.T) {
	db := openTestStore(t)
	ctx := context.Background()
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	a := NewAggregator()
	a.now = clk.now
	minute := clk.t.Truncate(time.Minute).Add(-time.Minute)
	temp := 50.0
	add := func(sec int, cpu float64, withTemp bool) {
		s := proto.Sample{TS: minute.Add(time.Duration(sec) * time.Second).UnixMilli(), CPU: cpu, MemUsed: 50}
		if withTemp {
			s.TempCPU = &temp
		}
		a.Add("h", &s, 100, 0)
	}
	// First part: 6 samples, a spike to 90 at 10 s.
	for sec := 0; sec < 30; sec += 5 {
		cpu := 10.0
		if sec == 10 {
			cpu = 90
		}
		add(sec, cpu, true)
	}
	clk.t = clk.t.Add(sweepGrace * time.Second)
	a.Sweep(clk.t, false)
	if err := db.writeRows(ctx, drain(a)); err != nil {
		t.Fatal(err)
	}
	// The rest of the minute arrives later: 6 samples at 30, no temperature.
	for sec := 30; sec < 60; sec += 5 {
		add(sec, 30, false)
	}
	a.Sweep(clk.t, true)
	if err := db.writeRows(ctx, drain(a)); err != nil {
		t.Fatal(err)
	}
	var cpu, cpuMax, tmp float64
	var n int
	if err := db.QueryRow("SELECT cpu, cpu_max, temp, n FROM host_1m WHERE host_id='h' AND ts=?", minute.Unix()).Scan(&cpu, &cpuMax, &tmp, &n); err != nil {
		t.Fatal(err)
	}
	want := (10*5 + 90 + 30*6) / 12.0
	if math.Abs(cpu-want) > 1e-9 || cpuMax != 90 || tmp != 50 || n != 12 {
		t.Fatalf("merged row: cpu=%v (want %v) max=%v temp=%v n=%d", cpu, want, cpuMax, tmp, n)
	}
}

// An agent clock 90 s behind (accepted by the signature check) must still
// get whole buckets: completion is decided by arrival time.
func TestSweepByArrivalWithSlowClock(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0).Truncate(time.Minute)}
	a := NewAggregator()
	a.now = clk.now
	var rows []row
	for i := 0; i < 36; i++ { // 3 minutes of 5 s samples, sweeping as the server does
		s := proto.Sample{TS: clk.t.Add(-90 * time.Second).UnixMilli(), CPU: 1}
		a.Add("h", &s, 0, 0)
		clk.t = clk.t.Add(5 * time.Second)
		a.Sweep(clk.t, false)
		rows = append(rows, drain(a)...)
	}
	full := 0
	for i, r := range rows {
		if r.table != "host_1m" {
			continue
		}
		// The first minute starts halfway (the agent's clock is at :30).
		if n := r.vals[len(r.vals)-1].(int64); n == 12 {
			full++
		} else if i > 0 && full > 0 {
			t.Fatalf("1m bucket at %v cut short: n=%d", r.vals[1], n)
		}
	}
	if full < 2 {
		t.Fatalf("only %d whole minutes stored", full)
	}
	// A host that goes quiet still gets its last bucket written.
	clk.t = clk.t.Add(sweepGrace * time.Second)
	a.Sweep(clk.t, false)
	if len(a.buckets) != 0 {
		t.Fatalf("%d buckets left after the host went quiet", len(a.buckets))
	}
}

// Re-sent samples (the agent missed the reply) are not counted twice, and
// partial containers leave no zeros behind.
func TestAggregatorSkipsResendsAndPartial(t *testing.T) {
	a := NewAggregator()
	base := time.Unix(1_800_000_000, 0).Truncate(time.Minute)
	smp := func(sec int) *proto.Sample {
		return &proto.Sample{TS: base.Add(time.Duration(sec) * time.Second).UnixMilli(), CPU: 1,
			Containers: []proto.Container{{Name: "web", State: "running", CPU: 5}, {Name: "new", State: "running", Partial: true}}}
	}
	a.Add("h", smp(0), 0, 0)
	a.Add("h", smp(1), 0, 0)
	a.Add("h", smp(1), 0, 0) // re-send
	a.Add("h", smp(0), 0, 0)
	if b := a.buckets[bucketKey{host: "h", secs: 10}]; b == nil || b.n != 2 {
		t.Fatalf("bucket counts re-sent samples: %+v", b)
	}
	if b := a.buckets[bucketKey{host: "h", name: "new", secs: 10}]; b != nil {
		t.Fatal("partial container aggregated")
	}
	a.Forget("h")
	a.Add("h", smp(0), 0, 0) // after a delete and re-add the host starts afresh
	if b := a.buckets[bucketKey{host: "h", secs: 10}]; b == nil || b.n != 1 {
		t.Fatal("forgotten host not accepted again")
	}
}

// Retention holds however many rows expired: the purge loops in batches.
func TestPurgeLoopsUntilDone(t *testing.T) {
	db := openTestStore(t)
	ctx := context.Background()
	now := time.Now()
	old := now.Add(-tiers[0].retention - time.Hour).Unix()
	n := 2*purgeBatch + 123
	rows := make([]row, 0, n+1)
	for i := 0; i < n; i++ {
		rows = append(rows, hostRow("host_10s", "h", old-int64(i), 1, 1))
	}
	rows = append(rows, hostRow("host_10s", "h", now.Unix(), 1, 1))
	if err := db.writeRows(ctx, rows); err != nil {
		t.Fatal(err)
	}
	PurgeOld(ctx, db, now, time.Minute)
	if got := count(t, db, "SELECT COUNT(*) FROM host_10s"); got != 1 {
		t.Fatalf("%d rows left, want only the fresh one", got)
	}
}

// On SQLite the purge leaves gaps for other writers: a write that arrives
// during a long purge is done before the purge is.
func TestPurgeLetsWritersIn(t *testing.T) {
	db := openTestStore(t)
	ctx := context.Background()
	now := time.Now()
	old := now.Add(-tiers[0].retention - time.Hour).Unix()
	rows := make([]row, 0, 4*purgeBatch)
	for i := range 4 * purgeBatch {
		rows = append(rows, hostRow("host_10s", "h", old-int64(i), 1, 1))
	}
	if err := db.writeRows(ctx, rows); err != nil {
		t.Fatal(err)
	}
	purged := make(chan struct{})
	go func() {
		defer close(purged)
		PurgeOld(ctx, db, now, time.Minute)
	}()
	time.Sleep(10 * time.Millisecond)
	if err := db.writeRows(ctx, []row{hostRow("host_10s", "w", now.Unix(), 1, 1)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-purged:
		t.Fatal("the write waited for the whole purge")
	default:
	}
	<-purged
	if got := count(t, db, "SELECT COUNT(*) FROM host_10s"); got != 1 {
		t.Fatalf("%d rows left, want only the fresh one", got)
	}

	// Stopped (shutdown): no further rounds.
	if err := db.writeRows(ctx, rows); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	PurgeOld(cctx, db, now, time.Minute)
	if got := count(t, db, "SELECT COUNT(*) FROM host_10s"); got != len(rows)+1 {
		t.Fatalf("%d rows left after a cancelled purge, want %d", got, len(rows)+1)
	}
}

// An installation created before the sample-count column: migration adds
// it, old rows count as one sample, and merging works on them.
func TestMigrateOlderSQLiteSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE hosts (id TEXT NOT NULL PRIMARY KEY, name TEXT NOT NULL, secret_hash BLOB NOT NULL,
			static_json TEXT NULL, disks_json TEXT NULL, created_at INTEGER NOT NULL, last_seen INTEGER NULL)`,
		`CREATE TABLE host_1m (host_id TEXT NOT NULL, ts INTEGER NOT NULL,
			cpu REAL, cpu_max REAL, mem REAL, mem_max REAL, swap REAL, load1 REAL, temp REAL, temp_max REAL, power REAL,
			disk_r REAL, disk_w REAL, net_rx REAL, net_tx REAL, PRIMARY KEY (host_id, ts))`,
		`INSERT INTO host_1m (host_id, ts, cpu, cpu_max) VALUES ('h', 60, 10, 20)`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()

	ctx := context.Background()
	db, err := OpenStore(ctx, Config{SQLitePath: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.migrate(ctx); err != nil { // idempotent
		t.Fatal(err)
	}
	if n := count(t, db, "SELECT n FROM host_1m WHERE host_id='h'"); n != 1 {
		t.Fatalf("old row n=%d, want 1", n)
	}
	for _, tb := range writerTables {
		if n := count(t, db, "SELECT COUNT(*) FROM pragma_table_info(?) WHERE name='n'", tb); n != 1 {
			t.Fatalf("%s has no n column", tb)
		}
	}
	if n := count(t, db, "SELECT COUNT(*) FROM pragma_table_info('hosts') WHERE name IN ('docker_on','pending_secret')"); n != 2 {
		t.Fatal("hosts columns not added")
	}
	if err := db.writeRows(ctx, []row{hostRow("host_1m", "h", 60, 40, 3)}); err != nil {
		t.Fatal(err)
	}
	var cpu, cpuMax float64
	if err := db.QueryRow("SELECT cpu, cpu_max FROM host_1m WHERE host_id='h'").Scan(&cpu, &cpuMax); err != nil {
		t.Fatal(err)
	}
	if cpu != (10+40*3)/4.0 || cpuMax != 40 {
		t.Fatalf("merge into old row: cpu=%v max=%v", cpu, cpuMax)
	}
}

// After an outage of several hours every missed hour is rolled up, not
// only the last two.
func TestRollupCatchUp(t *testing.T) {
	db := openTestStore(t)
	ctx := context.Background()
	now := time.Now()
	cur := now.Truncate(time.Hour)
	var rows []row
	for h := 6; h >= 1; h-- {
		hs := cur.Add(-time.Duration(h) * time.Hour).Unix()
		rows = append(rows, hostRow("host_1m", "h", hs, float64(h), 1), hostRow("host_1m", "h", hs+1800, float64(h), 1))
	}
	if err := db.writeRows(ctx, rows); err != nil {
		t.Fatal(err)
	}
	// The last run before the outage stored the hour 6 h ago.
	if err := RollupHour(ctx, db, cur.Add(-6*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	catchUpRollups(ctx, db, now)
	if n := count(t, db, "SELECT COUNT(*) FROM host_1h WHERE host_id='h'"); n != 6 {
		t.Fatalf("%d hourly rows, want 6", n)
	}
	// A fresh database with recent 1 min rows and no hourly rows at all.
	db2 := openTestStore(t)
	if err := db2.writeRows(ctx, rows); err != nil {
		t.Fatal(err)
	}
	catchUpRollups(ctx, db2, now)
	if n := count(t, db2, "SELECT COUNT(*) FROM host_1h WHERE host_id='h'"); n != 6 {
		t.Fatalf("fresh DB: %d hourly rows, want 6", n)
	}
}

// MON_DB_TLS / MON_DB_CA map onto the driver's TLS settings.
func TestDBTLSOption(t *testing.T) {
	parse := func() *mysql.Config {
		c, err := mysql.ParseDSN("u:p@tcp(db.example:3306)/m?tls=preferred")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := parse()
	if err := applyDBTLS(c, "", ""); err != nil || c.TLSConfig != "preferred" {
		t.Fatalf("DSN setting not kept: %v %q", err, c.TLSConfig)
	}
	c = parse()
	if err := applyDBTLS(c, "true", ""); err != nil || c.TLSConfig != "true" || c.TLS != nil || c.AllowFallbackToPlaintext {
		t.Fatalf("true: %v %+v", err, c)
	}
	if _, err := mysql.NewConnector(c); err != nil {
		t.Fatal(err)
	}
	if err := applyDBTLS(parse(), "yes", ""); err == nil {
		t.Fatal("bad mode accepted")
	}

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "db ca"}, IsCA: true,
		BasicConstraintsValid: true, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	c = parse()
	if err := applyDBTLS(c, "", ca); err != nil || c.TLS == nil || c.TLS.RootCAs == nil {
		t.Fatalf("CA file: %v", err)
	}
	if err := applyDBTLS(parse(), "skip-verify", ca); err == nil {
		t.Fatal("CA with skip-verify accepted")
	}
	if err := applyDBTLS(parse(), "", filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Fatal("missing CA file accepted")
	}
}
