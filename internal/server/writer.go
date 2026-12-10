package server

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"
)

// The writer stores the aggregator's rows. SSD wear follows the number of
// commits far more than the number of rows (each SQLite commit appends whole
// 4 KB pages per touched index leaf to the WAL; each InnoDB commit is a log
// flush), so rows are collected for a minute and written in one transaction.
const (
	flushEvery  = time.Minute
	flushOffset = 10 * time.Second // just after each minute, so its 1m rows are in the batch
	flushRows   = 20000            // write early once this many rows wait

	// While the database fails, rows wait here: bounded by count (~450 B
	// each) and age, oldest dropped first.
	maxBacklog    = 60000
	maxBacklogAge = 30 * time.Minute
	retryMin      = 5 * time.Second
	retryMax      = 30 * time.Second
	// Failing this long (or a backlog half the cap): pushes get 503 and
	// Retry-After, so agents keep their samples and send them again later.
	busyAfter = 30 * time.Second
	busyRetry = 10 // seconds

	maxStmtVars = 32000 // SQLite allows 32,766 bound variables per statement
	splitBudget = 64    // sub-transactions per flush spent isolating rejected rows
	txTimeout   = 30 * time.Second
)

type writer struct {
	db   *Store
	agg  *Aggregator
	rows []row // oldest first: new rows and rows kept for a retry

	failingSince time.Time // zero while writes succeed
	backoff      time.Duration
	lost         int // rows given up since the last log line
	logAt        time.Time
}

// RunWriter stores rows until ctx ends, then drains and writes what is left.
func (a *Aggregator) RunWriter(ctx context.Context, db *Store) {
	w := &writer{db: db, agg: a}
	timer := time.NewTimer(time.Until(nextFlush(time.Now())))
	defer timer.Stop()
	for {
		select {
		case r := <-a.out:
			w.add(r)
			if len(w.rows) >= flushRows && w.failingSince.IsZero() {
				w.flush(context.Background(), time.Now())
			}
		case <-timer.C:
			w.flush(context.Background(), time.Now())
			timer.Reset(time.Until(w.next(time.Now())))
		case <-ctx.Done():
		drain:
			for {
				select {
				case r := <-a.out:
					w.add(r)
				default:
					break drain
				}
			}
			// Bounded: the container is stopped soon after (stop_grace_period).
			fctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			w.flush(fctx, time.Now())
			cancel()
			if n := len(w.rows) + w.lost; n > 0 {
				log.Printf("종료: DB에 기록하지 못한 행 %d개를 버립니다", n)
			}
			return
		}
	}
}

// nextFlush is the next flush time after now, aligned to the minute.
func nextFlush(now time.Time) time.Time {
	t := now.Truncate(flushEvery).Add(flushOffset)
	if !t.After(now) {
		t = t.Add(flushEvery)
	}
	return t
}

func (w *writer) next(now time.Time) time.Time {
	if !w.failingSince.IsZero() {
		return now.Add(w.backoff)
	}
	return nextFlush(now)
}

func (w *writer) add(r row) {
	w.rows = append(w.rows, r)
	if n := len(w.rows) - maxBacklog; n > 0 {
		w.dropOldest(n)
	}
}

func (w *writer) dropOldest(n int) {
	clear(w.rows[:n]) // let the GC have them before the array is reallocated
	w.rows = w.rows[n:]
	w.lost += n
}

// flush writes everything waiting. On failure the rows stay for the next
// attempt (with backoff) instead of being lost.
func (w *writer) flush(ctx context.Context, now time.Time) {
	w.dropGone()
	if len(w.rows) > 0 {
		kept, rejected, err := w.store(ctx, w.rows)
		w.lost += rejected
		if len(kept) == 0 {
			clear(w.rows)
			w.rows = w.rows[:0]
		} else {
			w.rows = kept
		}
		if err != nil {
			w.failed(now, err)
			w.logLost(now)
			return
		}
	} else if !w.failingSince.IsZero() {
		// Nothing left to write (expired or of deleted hosts) proves
		// nothing: check the DB takes writes before ending the 503s.
		if err := w.db.writable(ctx); err != nil {
			w.failed(now, err)
			w.logLost(now)
			return
		}
	}
	if !w.failingSince.IsZero() {
		log.Printf("DB 기록 복구 (%s 동안 실패)", now.Sub(w.failingSince).Round(time.Second))
	}
	w.failingSince, w.backoff = time.Time{}, 0
	w.agg.busy.Store(0)
	w.logLost(now)
}

func (w *writer) failed(now time.Time, err error) {
	if w.failingSince.IsZero() {
		w.failingSince, w.logAt = now, now
		log.Printf("DB 기록 실패, 행 %d개를 보관하고 다시 시도합니다: %v", len(w.rows), err)
	} else if now.Sub(w.logAt) >= 5*time.Minute {
		w.logAt = now
		log.Printf("DB 기록 실패 %s째, 행 %d개 대기 중: %v", now.Sub(w.failingSince).Round(time.Second), len(w.rows), err)
	}
	w.backoff = min(max(2*w.backoff, retryMin), retryMax)
	// Rows are in emit order: expire from the front.
	i := 0
	for i < len(w.rows) && now.Unix()-w.rows[i].at > int64(maxBacklogAge/time.Second) {
		i++
	}
	if i > 0 {
		w.dropOldest(i)
	}
	if now.Sub(w.failingSince) >= busyAfter || len(w.rows) >= maxBacklog/2 {
		w.agg.busy.Store(busyRetry)
	}
}

// dropGone removes rows of hosts deleted since the rows were emitted.
func (w *writer) dropGone() {
	w.agg.mu.Lock()
	defer w.agg.mu.Unlock()
	if len(w.agg.gone) == 0 {
		return
	}
	keep := w.rows[:0]
	for _, r := range w.rows {
		if !w.agg.gone[r.vals[0].(string)] {
			keep = append(keep, r)
		}
	}
	clear(w.rows[len(keep):])
	w.rows = keep
}

// logLost reports given-up rows at most once a minute.
func (w *writer) logLost(now time.Time) {
	if w.lost > 0 && now.Sub(w.logAt) >= time.Minute {
		log.Printf("DB에 기록하지 못한 행 %d개를 버렸습니다", w.lost)
		w.lost, w.logAt = 0, now
	}
}

// store writes rows in one transaction. If that fails while the database
// answers, the database refused something in the batch: halves are written
// in their own transactions to find the rows it rejects, so one bad row
// cannot hold back all the others. A row is only given up when it fails on
// its own while other writes of the same flush succeed; when nothing at all
// can be written (DB down, disk full, locked) every row is kept.
func (w *writer) store(ctx context.Context, rows []row) (kept []row, rejected int, err error) {
	err = w.db.writeRows(ctx, rows)
	if err == nil {
		return nil, 0, nil
	}
	if len(rows) == 1 || !w.db.alive(ctx) {
		return rows, 0, err
	}
	// Bounded in count and in time (a DB that hangs now must not hold the
	// writer for every sub-transaction's timeout); the rest waits.
	ctx, cancel := context.WithTimeout(ctx, txTimeout)
	defer cancel()
	var bad []row
	var badErr error
	wrote := false
	budget := splitBudget
	var split func(rs []row)
	split = func(rs []row) {
		if budget == 0 || ctx.Err() != nil {
			kept = append(kept, rs...)
			return
		}
		budget--
		e := w.db.writeRows(ctx, rs)
		switch {
		case e == nil:
			wrote = true
		case ctx.Err() != nil: // out of time, not a verdict on these rows
			kept = append(kept, rs...)
		case len(rs) == 1:
			bad, badErr = append(bad, rs[0]), e
		default:
			split(rs[:len(rs)/2])
			split(rs[len(rs)/2:])
		}
	}
	split(rows[:len(rows)/2])
	split(rows[len(rows)/2:])
	if !wrote {
		return rows, 0, err
	}
	if len(bad) > 0 {
		log.Printf("DB가 거부한 행 %d개를 버립니다 (%s 등): %v", len(bad), bad[0].table, badErr)
	}
	return kept, len(bad), nil
}

// writeRows upserts rows of the writer's tables in one transaction, each
// table in as few statements as the bound-variable limit allows.
func (s *Store) writeRows(ctx context.Context, rows []row) error {
	ctx, cancel := context.WithTimeout(ctx, txTimeout)
	defer cancel()
	var order []string
	byTable := map[string][]row{}
	for _, r := range rows {
		if _, ok := byTable[r.table]; !ok {
			order = append(order, r.table)
		}
		byTable[r.table] = append(byTable[r.table], r)
	}
	return withTx(ctx, s, func(tx *sql.Tx) error {
		for _, t := range order {
			rs := byTable[t]
			per := max(1, maxStmtVars/len(rs[0].cols))
			for len(rs) > 0 {
				n := min(per, len(rs))
				if err := s.upsertRows(ctx, tx, rs[:n]); err != nil {
					return fmt.Errorf("%s: %w", t, err)
				}
				rs = rs[n:]
			}
		}
		return nil
	})
}

// upsertRows is one multi-row INSERT that merges into existing rows.
func (s *Store) upsertRows(ctx context.Context, tx *sql.Tx, rows []row) error {
	cols := rows[0].cols
	var sb strings.Builder
	fmt.Fprintf(&sb, "INSERT INTO %s (%s) VALUES ", rows[0].table, strings.Join(cols, ","))
	ph := "(" + strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",") + ")"
	args := make([]any, 0, len(rows)*len(cols))
	for i, r := range rows {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(ph)
		args = append(args, r.vals...)
	}
	var avg, mx []string
	for _, c := range cols {
		switch c {
		case "host_id", "name", "ts", "n":
		case "cpu_max", "mem_max", "temp_max":
			mx = append(mx, c)
		default:
			avg = append(avg, c)
		}
	}
	sb.WriteString(s.mergeTail(avg, mx))
	_, err := tx.ExecContext(ctx, sb.String(), args...)
	return err
}
