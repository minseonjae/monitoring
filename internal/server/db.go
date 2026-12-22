package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	_ "modernc.org/sqlite" // pure Go, no cgo
)

//go:embed schema.sql
var schemaMariaDB string

//go:embed schema_sqlite.sql
var schemaSQLite string

// Store is the database handle plus the few places where MariaDB and SQLite
// syntax differ. Everything else is portable SQL.
type Store struct {
	*sql.DB
	SQLite bool
}

// OpenStore opens SQLite when cfg.SQLitePath is set, MariaDB otherwise, and
// applies the schema.
func OpenStore(ctx context.Context, cfg Config) (*Store, error) {
	var st *Store
	var err error
	if cfg.SQLitePath != "" {
		st, err = openSQLite(cfg.SQLitePath)
	} else {
		st, err = openMariaDB(ctx, cfg)
	}
	if err != nil {
		return nil, err
	}
	if err := st.migrate(ctx); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}

func openSQLite(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	q := url.Values{}
	for _, p := range []string{"journal_mode(WAL)", "busy_timeout(10000)", "synchronous(NORMAL)", "foreign_keys(1)", "temp_store(MEMORY)"} {
		q.Add("_pragma", p)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	// WAL allows concurrent readers; writers queue on busy_timeout.
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("SQLite 열기 실패 (%s): %w", path, err)
	}
	return &Store{DB: db, SQLite: true}, nil
}

// openMariaDB connects to the shared instance: small pool, bounded queries.
func openMariaDB(ctx context.Context, c Config) (*Store, error) {
	cfg, err := mysql.ParseDSN(c.DSN)
	if err != nil {
		return nil, fmt.Errorf("MON_DB_DSN 형식 오류: %w", err)
	}
	cfg.ParseTime = false
	cfg.Loc = time.UTC
	cfg.InterpolateParams = true // one round trip per query instead of prepare+exec
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	cfg.Params["time_zone"] = "'+00:00'"
	if err := applyDBTLS(cfg, c.DBTLS, c.DBCA); err != nil {
		return nil, err
	}

	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("MON_DB_DSN 형식 오류: %w", err)
	}
	db := sql.OpenDB(conn)
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(30 * time.Minute)

	// The DB may still be starting (docker compose); retry for a while.
	deadline := time.Now().Add(60 * time.Second)
	for {
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = db.PingContext(pctx)
		cancel()
		if err == nil {
			return &Store{DB: db}, nil
		}
		if time.Now().After(deadline) {
			db.Close()
			return nil, fmt.Errorf("MariaDB 연결 실패: %w", err)
		}
		select {
		case <-ctx.Done():
			db.Close()
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// applyDBTLS encrypts the link to an external MariaDB (MON_DB_TLS). The
// metrics, host keys and settings otherwise cross the network in plain
// text. A tls= parameter in MON_DB_DSN keeps working when MON_DB_TLS is
// unset. With MON_DB_CA the server certificate is checked against that CA
// (a DB with a self-signed or private-CA certificate).
func applyDBTLS(cfg *mysql.Config, mode, caFile string) error {
	if mode == "" && caFile == "" {
		return nil
	}
	if caFile != "" {
		if mode != "" && mode != "true" {
			return errors.New("MON_DB_CA는 MON_DB_TLS=true와 함께만 쓸 수 있습니다")
		}
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return fmt.Errorf("MON_DB_CA 읽기 실패: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return fmt.Errorf("MON_DB_CA에 PEM 인증서가 없습니다: %s", caFile)
		}
		// ServerName is filled in from the DSN address by the driver.
		cfg.TLS = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		return nil
	}
	switch mode {
	case "true", "skip-verify", "preferred", "false":
		cfg.TLS, cfg.TLSConfig = nil, mode // the driver builds it in NewConnector
		cfg.AllowFallbackToPlaintext = false
		return nil
	}
	return fmt.Errorf("MON_DB_TLS는 true, skip-verify, preferred, false 중 하나여야 합니다 (%q)", mode)
}

// migrate applies the idempotent schema (CREATE TABLE IF NOT EXISTS only).
func (s *Store) migrate(ctx context.Context) error {
	schema := schemaMariaDB
	if s.SQLite {
		schema = schemaSQLite
	}
	// The finest tier was 5 s before it became 10 s: keep its rows (the
	// history query folds them into 10 s steps) under the new name.
	for _, t := range [][2]string{{"host_5s", "host_10s"}, {"container_5s", "container_10s"}} {
		if err := s.renameTable(ctx, t[0], t[1]); err != nil {
			if s.SQLite {
				return fmt.Errorf("테이블 이름 변경 실패 (%s → %s): %w", t[0], t[1], err)
			}
			// MariaDB needs DROP on the old table to rename it, and accounts
			// made by an older mariadb-init.sql do not have it. Start anyway
			// with a new empty table: only the newest hours of the finest
			// tier are in the old one.
			log.Printf("테이블 이름 변경 실패 (%s → %s): %v — 새 %s 테이블로 시작합니다(1시간 그래프의 지난 구간만 비어 보임). "+
				"남은 %s 테이블은 DB 관리자 계정으로 DROP TABLE %s 하면 지워집니다", t[0], t[1], err, t[1], t[0], t[0])
		}
	}
	for _, stmt := range strings.Split(schema, "-- next") {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" || isOnlyComments(stmt) {
			continue
		}
		if _, err := s.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("스키마 적용 실패: %w\n%s", err, firstLine(stmt))
		}
	}
	// Added after the first release.
	if err := s.addColumn(ctx, "hosts", "docker_on", "SMALLINT NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// Key rotation: the new secret, until the agent first signs with it.
	if err := s.addColumn(ctx, "hosts", "pending_secret", "VARCHAR(64) NULL"); err != nil {
		return err
	}
	// Samples behind each 10 s / 1 min row, so a bucket written again (late
	// samples, a restart mid-bucket) is merged by weight, not overwritten.
	// Rows from before this column count as one sample.
	for _, t := range writerTables {
		if err := s.addColumn(ctx, t, "n", "INT NOT NULL DEFAULT 1"); err != nil {
			return err
		}
	}
	// Retention deletes by ts; without an index each batch scans the table.
	for _, t := range []string{"host_10s", "host_1m", "host_1h", "container_10s", "container_1m", "container_1h", "disk_1h"} {
		if err := s.ensureIndex(ctx, t, t+"_ts", "ts"); err != nil {
			return fmt.Errorf("인덱스 생성 실패 (%s): %w", t, err)
		}
	}
	return nil
}

// tableExists reports whether the table is in the current database.
func (s *Store) tableExists(ctx context.Context, table string) (bool, error) {
	q := "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=?"
	if s.SQLite {
		q = "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?"
	}
	var n int
	err := s.QueryRowContext(ctx, q, table).Scan(&n)
	return n > 0, err
}

// renameTable renames from to to once: only while from exists and to does
// not. Its retention index keeps the old name; it is dropped here and
// ensureIndex creates the one named after the new table.
func (s *Store) renameTable(ctx context.Context, from, to string) error {
	if ok, err := s.tableExists(ctx, from); err != nil || !ok {
		return err
	}
	if ok, err := s.tableExists(ctx, to); err != nil || ok {
		return err
	}
	if _, err := s.ExecContext(ctx, "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
		return err
	}
	if s.SQLite {
		_, err := s.ExecContext(ctx, "DROP INDEX IF EXISTS "+from+"_ts")
		return err
	}
	var n int
	if err := s.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND INDEX_NAME=?", to, from+"_ts").Scan(&n); err != nil || n == 0 {
		return err
	}
	_, err := s.ExecContext(ctx, "ALTER TABLE "+to+" DROP INDEX "+from+"_ts")
	return err
}

// ensureIndex creates an index once. MySQL 8 has no CREATE INDEX IF NOT
// EXISTS (MariaDB and SQLite do), so MariaDB/MySQL ask information_schema.
func (s *Store) ensureIndex(ctx context.Context, table, name, cols string) error {
	if s.SQLite {
		_, err := s.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS "+name+" ON "+table+" ("+cols+")")
		return err
	}
	var n int
	if err := s.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND INDEX_NAME=?", table, name).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := s.ExecContext(ctx, "CREATE INDEX "+name+" ON "+table+" ("+cols+")")
	return err
}

// addColumn adds a column to an existing table once.
func (s *Store) addColumn(ctx context.Context, table, col, def string) error {
	q := "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND COLUMN_NAME=?"
	if s.SQLite {
		q = "SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?"
	}
	var n int
	if err := s.QueryRowContext(ctx, q, table, col).Scan(&n); err != nil {
		return fmt.Errorf("스키마 확인 실패 (%s.%s): %w", table, col, err)
	}
	if n > 0 {
		return nil
	}
	if _, err := s.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN "+col+" "+def); err != nil {
		return fmt.Errorf("스키마 변경 실패 (%s.%s): %w", table, col, err)
	}
	return nil
}

// upsertTail is the "update on duplicate key" clause for the given columns.
func (s *Store) upsertTail(cols []string) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		if s.SQLite {
			parts[i] = c + "=excluded." + c
		} else {
			parts[i] = c + "=VALUES(" + c + ")"
		}
	}
	if s.SQLite {
		return " ON CONFLICT DO UPDATE SET " + strings.Join(parts, ",")
	}
	return " ON DUPLICATE KEY UPDATE " + strings.Join(parts, ",")
}

// mergeTail is the upsert clause for the writer's 10 s and 1 min rows. A
// bucket written a second time (samples that arrived after it was stored,
// or the rest of a bucket after a restart) is merged with the stored row:
// averages weighted by the sample count n, maxima by the larger value, and
// a NULL on either side keeps the other. n must be the last column updated:
// MariaDB evaluates the SET list left to right with updated values.
func (s *Store) mergeTail(avg, maxCols []string) string {
	ex := func(c string) string { return "VALUES(" + c + ")" }
	if s.SQLite {
		ex = func(c string) string { return "excluded." + c }
	}
	greatest := "GREATEST"
	if s.SQLite {
		greatest = "MAX" // multi-argument MAX is SQLite's GREATEST
	}
	parts := make([]string, 0, len(avg)+len(maxCols)+1)
	for _, c := range avg {
		parts = append(parts, fmt.Sprintf("%[1]s=CASE WHEN %[2]s IS NULL THEN %[1]s WHEN %[1]s IS NULL THEN %[2]s ELSE (%[1]s*n+%[2]s*%[3]s)/(n+%[3]s) END",
			c, ex(c), ex("n")))
	}
	for _, c := range maxCols {
		parts = append(parts, fmt.Sprintf("%[1]s=%[3]s(COALESCE(%[1]s,%[2]s),COALESCE(%[2]s,%[1]s))", c, ex(c), greatest))
	}
	parts = append(parts, "n=n+"+ex("n"))
	if s.SQLite {
		return " ON CONFLICT DO UPDATE SET " + strings.Join(parts, ",")
	}
	return " ON DUPLICATE KEY UPDATE " + strings.Join(parts, ",")
}

// alive reports whether the database answers at all, to tell an outage
// from a statement the database rejects.
func (s *Store) alive(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return s.PingContext(ctx) == nil
}

// writable opens and commits a write transaction that changes nothing.
// Unlike a ping it fails while writes do: SQLite's write lock cannot be had,
// the database is closed or read-only.
func (s *Store) writable(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, txTimeout)
	defer cancel()
	return withTx(ctx, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM host_10s WHERE 1=0")
		return err
	})
}

// fromDual completes a FROM-less SELECT that has a WHERE clause.
func (s *Store) fromDual() string {
	if s.SQLite {
		return ""
	}
	return " FROM DUAL"
}

// purgeBatch is how many rows one delete statement removes at most.
const purgeBatch = 5000

// deleteBatch deletes up to purgeBatch matching rows; it returns how many
// went. Small batches keep locks short on the shared database.
func (s *Store) deleteBatch(ctx context.Context, table, where string, args ...any) (int64, error) {
	lim := fmt.Sprint(purgeBatch)
	q := "DELETE FROM " + table + " WHERE " + where + " LIMIT " + lim
	if s.SQLite {
		q = "DELETE FROM " + table + " WHERE rowid IN (SELECT rowid FROM " + table + " WHERE " + where + " LIMIT " + lim + ")"
	}
	res, err := s.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// deleteAll repeats deleteBatch until nothing (or maxBatches) is left.
func (s *Store) deleteAll(ctx context.Context, maxBatches int, table, where string, args ...any) error {
	for i := 0; i < maxBatches; i++ {
		n, err := s.deleteBatch(ctx, table, where, args...)
		if err != nil {
			return err
		}
		if n < purgeBatch {
			return nil
		}
	}
	return nil
}

func isOnlyComments(s string) bool {
	for _, line := range strings.Split(s, "\n") {
		if l := strings.TrimSpace(line); l != "" && !strings.HasPrefix(l, "--") {
			return false
		}
	}
	return true
}

func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if l := strings.TrimSpace(line); l != "" && !strings.HasPrefix(l, "--") {
			return l
		}
	}
	return ""
}
