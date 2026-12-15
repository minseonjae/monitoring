package server

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"monitoring/internal/proto"
)

// Storage tiers. Samples arrive every 1 s (someone watching) or 10 s; the
// 10 s and 1 min tiers are aggregated in memory and written once per bucket.
// The 1 h tier is computed in SQL from the 1 min tier.
var (
	hostCols    = []string{"cpu", "mem", "swap", "load1", "temp", "power", "disk_r", "disk_w", "net_rx", "net_tx"}
	hostMaxCols = map[string]string{"cpu": "cpu_max", "mem": "mem_max", "temp": "temp_max"}
	ctrCols     = []string{"cpu", "mem", "net_rx", "net_tx", "blk_r", "blk_w"}
	ctrMaxCols  = map[string]string{"cpu": "cpu_max", "mem": "mem_max"}
	// Only the 1h history range reads the 10 s tier; 3 h covers it plus the
	// 1 h window in which late samples are still accepted.
	tiers         = []tier{{"10s", 10, 3 * time.Hour}, {"1m", 60, 30 * 24 * time.Hour}, {"1h", 3600, 366 * 24 * time.Hour}}
	inMemoryTiers = tiers[:2]

	// writerTables are the tables the writer fills (and merges into).
	writerTables = []string{"host_10s", "host_1m", "container_10s", "container_1m"}
	// Column lists of the writer's rows, shared by every row of a table.
	hostRowCols = rowCols([]string{"host_id", "ts"}, hostCols, hostMaxCols)
	ctrRowCols  = rowCols([]string{"host_id", "name", "ts"}, ctrCols, ctrMaxCols)
)

// rowCols is keys, then each value column followed by its max column, then
// the sample count n.
func rowCols(keys, names []string, maxes map[string]string) []string {
	out := append([]string{}, keys...)
	for _, n := range names {
		out = append(out, n)
		if m, ok := maxes[n]; ok {
			out = append(out, m)
		}
	}
	return append(out, "n")
}

type tier struct {
	suffix    string
	secs      int64
	retention time.Duration
}

type colAcc struct {
	sum, max float64
	n        int
}

func (c *colAcc) add(v *float64) {
	if v == nil {
		return
	}
	if c.n == 0 || *v > c.max {
		c.max = *v
	}
	c.sum += *v
	c.n++
}

type bucket struct {
	start   int64
	n       int   // samples folded in
	lastAdd int64 // server time (unix s) of the latest sample; see Sweep
	cols    []colAcc
}

type bucketKey struct {
	host, name string // name is "" for the host itself
	secs       int64
}

// row is one aggregated bucket ready to be written.
type row struct {
	table string
	cols  []string // hostRowCols or ctrRowCols
	vals  []any
	at    int64 // unix s when it was emitted (retry age limit)
}

// Aggregator turns raw samples into 10 s and 1 min rows.
type Aggregator struct {
	mu      sync.Mutex
	buckets map[bucketKey]*bucket
	// newest is the newest sample time (ms) folded in per host. An agent
	// re-sends a batch whose reply it did not get; those samples are not
	// counted twice.
	newest  map[string]int64
	gone    map[string]bool // deleted hosts: the writer drops their waiting rows
	out     chan row
	dropped int       // rows lost to a full queue since the last log line
	dropLog time.Time // when that was last logged
	now     func() time.Time

	// busy is the Retry-After (seconds) for pushes while the writer cannot
	// store rows; 0 while it can. See handlePush.
	busy atomic.Int64
}

func NewAggregator() *Aggregator {
	return &Aggregator{buckets: map[bucketKey]*bucket{}, newest: map[string]int64{}, gone: map[string]bool{},
		out: make(chan row, 20000), now: time.Now}
}

// Busy is how long agents should wait before pushing again because the
// database is not taking writes (0: it is).
func (a *Aggregator) Busy() int { return int(a.busy.Load()) }

func pct(used, total uint64) *float64 {
	if total == 0 {
		return nil
	}
	v := float64(used) / float64(total) * 100
	return &v
}

func f(v float64) *float64 { return &v }

// Add folds one sample from a host into the buckets. Samples of a host come
// in time order; one that is not newer than the last is a re-send.
func (a *Aggregator) Add(hostID string, s *proto.Sample, memTotal, swapTotal uint64) {
	ts := s.TS / 1000
	var load1 *float64
	if len(s.Load) > 0 {
		load1 = f(s.Load[0])
	}
	hostVals := []*float64{
		f(s.CPU), pct(s.MemUsed, memTotal), pct(s.SwapUsed, swapTotal), load1,
		s.TempCPU, s.PowerW, f(s.DiskRead), f(s.DiskWrite), f(s.NetRx), f(s.NetTx),
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if s.TS <= a.newest[hostID] {
		return
	}
	a.newest[hostID] = s.TS
	now := a.now().Unix()
	a.addVals(bucketKey{host: hostID}, ts, now, hostVals)
	for i := range s.Containers {
		c := &s.Containers[i]
		// Partial: its numbers are unknown this time. Leave a gap rather
		// than store zeros.
		if c.State != "running" || c.Name == "" || c.Partial {
			continue
		}
		a.addVals(bucketKey{host: hostID, name: c.Name}, ts, now, []*float64{
			f(c.CPU), f(float64(c.MemUsed)), f(c.NetRx), f(c.NetTx), f(c.BlkRead), f(c.BlkWrite),
		})
	}
}

func (a *Aggregator) addVals(base bucketKey, ts, now int64, vals []*float64) {
	for _, t := range inMemoryTiers {
		k := base
		k.secs = t.secs
		start := ts - ts%t.secs
		b := a.buckets[k]
		if b != nil && b.start != start {
			a.emit(k, b)
			b = nil
		}
		if b == nil {
			b = &bucket{start: start, cols: make([]colAcc, len(vals))}
			a.buckets[k] = b
		}
		b.n++
		b.lastAdd = now
		for i, v := range vals {
			b.cols[i].add(v)
		}
	}
}

// sweepGrace: a bucket that received nothing for this long (server time)
// is written out. A bucket normally ends when the host's next sample falls
// in the next bucket; this only catches hosts that went quiet.
const sweepGrace = 20

// Sweep writes buckets whose host went quiet. When their samples arrived
// decides, not the bucket's own time against the server clock: a host
// whose clock runs behind would otherwise have every bucket cut short.
// Samples that still come later are merged into the stored row.
func (a *Aggregator) Sweep(now time.Time, force bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, b := range a.buckets {
		if force || now.Unix()-b.lastAdd >= sweepGrace {
			a.emit(k, b)
			delete(a.buckets, k)
		}
	}
	// One line a minute at most, instead of one per dropped row.
	if a.dropped > 0 && (force || now.Sub(a.dropLog) >= time.Minute) {
		log.Printf("기록 대기열이 가득 차 행 %d개를 버렸습니다 (DB 지연?)", a.dropped)
		a.dropped, a.dropLog = 0, now
	}
}

// Forget drops pending buckets of a deleted host, and rows of it still
// waiting in the writer, which would otherwise land after its history was
// purged.
func (a *Aggregator) Forget(hostID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.buckets {
		if k.host == hostID {
			delete(a.buckets, k)
		}
	}
	delete(a.newest, hostID)
	a.gone[hostID] = true // host ids are never reused
}

func (a *Aggregator) emit(k bucketKey, b *bucket) {
	names, maxes, cols := hostCols, hostMaxCols, hostRowCols
	if k.name != "" {
		names, maxes, cols = ctrCols, ctrMaxCols, ctrRowCols
	}
	r := row{table: writerTables[0], cols: cols, vals: make([]any, 0, len(cols)), at: a.now().Unix()}
	switch {
	case k.name == "" && k.secs == 60:
		r.table = writerTables[1]
	case k.name != "" && k.secs != 60:
		r.table = writerTables[2]
	case k.name != "":
		r.table = writerTables[3]
	}
	r.vals = append(r.vals, k.host)
	if k.name != "" {
		r.vals = append(r.vals, k.name)
	}
	r.vals = append(r.vals, b.start)
	for i, name := range names {
		c := b.cols[i]
		var avg, mx any
		if c.n > 0 {
			avg, mx = c.sum/float64(c.n), c.max
		}
		r.vals = append(r.vals, avg)
		if _, ok := maxes[name]; ok {
			r.vals = append(r.vals, mx)
		}
	}
	r.vals = append(r.vals, int64(b.n))
	select {
	case a.out <- r:
	default:
		a.dropped++ // logged by Sweep
	}
}

// RollupHour aggregates the 1 min tier into the 1 h tier for the hour that
// starts at hourStart. Idempotent (upsert), so it can safely re-run.
func RollupHour(ctx context.Context, db *Store, hourStart int64) error {
	build := func(table string, keys []string, names []string, maxes map[string]string) string {
		sel := append([]string{}, keys...)
		ins := append([]string{}, keys...)
		upd := []string{}
		for _, n := range names {
			sel = append(sel, "AVG("+n+")")
			ins = append(ins, n)
			upd = append(upd, n)
			if m, ok := maxes[n]; ok {
				sel = append(sel, "MAX("+m+")")
				ins = append(ins, m)
				upd = append(upd, m)
			}
		}
		groupKeys := strings.Join(keys[:len(keys)-1], ",")
		sel[len(keys)-1] = "?" // ts column = hour start
		return fmt.Sprintf("INSERT INTO %s_1h (%s) SELECT %s FROM %s_1m WHERE ts >= ? AND ts < ? GROUP BY %s",
			table, strings.Join(ins, ","), strings.Join(sel, ","), table, groupKeys) + db.upsertTail(upd)
	}
	queries := []string{
		build("host", []string{"host_id", "ts"}, hostCols, hostMaxCols),
		build("container", []string{"host_id", "name", "ts"}, ctrCols, ctrMaxCols),
	}
	for _, q := range queries {
		if _, err := db.ExecContext(ctx, q, hourStart, hourStart, hourStart+3600); err != nil {
			return err
		}
	}
	return nil
}

// purgePause: on SQLite, the purge waits this long between rounds. SQLite
// has one write lock and a waiting writer polls for it (at most 100 ms
// apart) rather than queueing, so without a pause the metric writer,
// logins and alerts would wait for the whole purge.
const purgePause = 150 * time.Millisecond

// PurgeOld deletes expired rows in small batches so the shared DB never sees
// one huge delete. It goes round the tables, one batch each, until nothing
// expired is left, so retention holds however many series there are; past
// the time budget it stops and the next run carries on.
func PurgeOld(ctx context.Context, db *Store, now time.Time, budget time.Duration) {
	type job struct {
		table, where string
		before       int64
	}
	var jobs []job
	for _, t := range tiers {
		cut := now.Add(-t.retention).Unix()
		jobs = append(jobs, job{"host_" + t.suffix, "ts < ?", cut}, job{"container_" + t.suffix, "ts < ?", cut})
	}
	year := now.Add(-tiers[2].retention).Unix()
	jobs = append(jobs, job{"disk_1h", "ts < ?", year}, job{"alerts", "ended_at IS NOT NULL AND started_at < ?", year})

	deadline := time.Now().Add(budget)
	for len(jobs) > 0 && ctx.Err() == nil {
		if time.Now().After(deadline) {
			log.Printf("보관 기간 지난 행 정리를 시간 안에 끝내지 못해 다음 정리 때 이어 합니다 (남은 표 %d개)", len(jobs))
			break
		}
		next := jobs[:0]
		for _, j := range jobs {
			n, err := db.deleteBatch(ctx, j.table, j.where, j.before)
			if err != nil {
				log.Printf("%s 정리 실패: %v", j.table, err)
				continue
			}
			if n >= purgeBatch {
				next = append(next, j)
			}
		}
		jobs = next
		if db.SQLite && len(jobs) > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(purgePause):
			}
		}
	}
	db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at < ?", now.Unix())
	db.ExecContext(ctx, "DELETE FROM enroll_tokens WHERE expires_at < ?", now.Add(-24*time.Hour).Unix())
}
