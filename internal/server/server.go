// Package server is the dashboard: agent ingest, storage, login, web UI.
package server

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web
var webFS embed.FS

func init() {
	// Not in Go's built-in table; the image has no /etc/mime.types.
	_ = mime.AddExtensionType(".woff2", "font/woff2")
}

type Server struct {
	cfg      Config
	db       *Store
	auth     *Auth
	state    *State
	agg      *Aggregator
	alerts   *Alerter
	nas      *nasManager
	tls      agentTLS
	done     chan struct{}
	doneOnce sync.Once
	hourlyOn atomic.Bool // a catch-up after a long outage may outlast the hour
}

func New(cfg Config, db *Store, st *State, alerts *Alerter) *Server {
	s := &Server{
		cfg:    cfg,
		db:     db,
		auth:   NewAuth(db, cfg.TrustProxy),
		state:  st,
		agg:    NewAggregator(),
		alerts: alerts,
		done:   make(chan struct{}),
	}
	s.nas = newNASManager(s)
	return s
}

func (s *Server) logf(format string, args ...any) { log.Printf(format, args...) }

func (s *Server) internalError(w http.ResponseWriter, what string, err error) {
	log.Printf("오류 (%s): %v", what, err)
	writeErr(w, http.StatusInternalServerError, "서버 오류")
}

// Handler builds all routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Agents use their own port (AgentHandler); say so instead of a
	// confusing 401 from the session check below.
	mux.HandleFunc("/api/agent/", misdirected)

	// Public auth endpoints.
	mux.HandleFunc("GET /api/auth/state", s.handleAuthState)
	mux.HandleFunc("POST /api/auth/setup", s.handleSetup)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)

	// Everything else needs a session.
	priv := http.NewServeMux()
	priv.HandleFunc("POST /api/auth/password", s.handlePassword)
	priv.HandleFunc("GET /api/hosts", s.handleHosts)
	priv.HandleFunc("GET /api/hosts/{id}", s.handleHost)
	priv.HandleFunc("GET /api/hosts/{id}/recent", s.handleRecent)
	priv.HandleFunc("GET /api/hosts/{id}/history", s.handleHistory)
	priv.HandleFunc("PATCH /api/hosts/{id}", s.handleRename)
	priv.HandleFunc("PUT /api/hosts/{id}/docker", s.handleSetDocker)
	priv.HandleFunc("DELETE /api/hosts/{id}", s.handleDeleteHost)
	priv.HandleFunc("POST /api/hosts/{id}/rotate-key", s.handleRotateKey)
	priv.HandleFunc("GET /api/agent-tls", s.handleGetAgentTLS)
	priv.HandleFunc("POST /api/agent-tls/next", s.handlePrepareAgentTLS)
	priv.HandleFunc("DELETE /api/agent-tls/next", s.handleCancelAgentTLS)
	priv.HandleFunc("POST /api/agent-tls/commit", s.handleCommitAgentTLS)
	priv.HandleFunc("POST /api/enroll-tokens", s.handleEnrollToken)
	priv.HandleFunc("GET /api/events", s.handleEvents)
	priv.HandleFunc("GET /api/alerts", s.handleAlerts)
	priv.HandleFunc("POST /api/nas", s.handleAddNAS)
	priv.HandleFunc("GET /api/nas/{id}", s.handleGetNAS)
	priv.HandleFunc("PUT /api/nas/{id}", s.handleUpdateNAS)
	priv.HandleFunc("GET /api/dashboards", s.handleListDashboards)
	priv.HandleFunc("POST /api/dashboards", s.handleCreateDashboard)
	priv.HandleFunc("PUT /api/dashboards/{id}", s.handleUpdateDashboard)
	priv.HandleFunc("DELETE /api/dashboards/{id}", s.handleDeleteDashboard)
	priv.HandleFunc("GET /api/alert-rules", s.handleGetRules)
	priv.HandleFunc("PUT /api/alert-rules", s.handlePutRules)
	priv.HandleFunc("POST /api/alert-rules/test", s.handleTestWebhook)
	mux.Handle("/api/", s.auth.Require(priv))

	// Web UI: one page; the script routes by path.
	static, _ := fs.Sub(webFS, "web")
	files := http.FileServerFS(static)
	mux.Handle("GET /assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Fonts never change (~1 MB): cache them; the rest is small and
		// revalidated so a new build shows up at once.
		if strings.HasPrefix(r.URL.Path, "/assets/fonts/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	}))
	index := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, static, "index.html")
	}
	mux.HandleFunc("GET /{$}", index)
	mux.HandleFunc("GET /login", index)
	mux.HandleFunc("GET /setup", index)
	mux.HandleFunc("GET /settings", index)
	mux.HandleFunc("GET /alerts", index)
	mux.HandleFunc("GET /hosts/{id}", index)
	mux.HandleFunc("GET /hosts/{id}/containers/{name}", index)
	mux.HandleFunc("GET /docker", index)
	mux.HandleFunc("GET /dashboards", index)
	mux.HandleFunc("GET /dashboards/{id}", index)
	mux.HandleFunc("GET /downloads/{file}", s.handleDownload)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.db.PingContext(ctx); err != nil {
			http.Error(w, "db unreachable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})

	return writeDeadlines(securityHeaders(s.sameOrigin(mux)))
}

// writeDeadlines bounds how long a response may take to send, so a client
// that stops reading cannot hold a goroutine and a file forever. The server
// has no WriteTimeout because of the SSE stream, which sets its own
// deadline before every write; it starts with none (a deadline stays on a
// kept-alive connection from its previous request).
func writeDeadlines(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var deadline time.Time
		switch {
		case r.URL.Path == "/api/events":
		case strings.HasPrefix(r.URL.Path, "/downloads/"):
			deadline = time.Now().Add(5 * time.Minute) // agent binaries, as on the agent port
		default:
			deadline = time.Now().Add(time.Minute)
		}
		_ = http.NewResponseController(w).SetWriteDeadline(deadline)
		next.ServeHTTP(w, r)
	})
}

// AgentListener applies MON_AGENT_ALLOW to connections on the agent port
// before the TLS handshake, so refused peers cost nothing. allowAgents
// still checks each request as well.
func (s *Server) AgentListener(l net.Listener) net.Listener {
	if len(s.cfg.AgentAllow) == 0 {
		return l
	}
	return &allowListener{Listener: l, ok: s.agentAllowed}
}

type allowListener struct {
	net.Listener
	ok      func(remote string) bool
	lastLog atomic.Int64
}

func (l *allowListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil || l.ok(c.RemoteAddr().String()) {
			return c, err
		}
		if now := time.Now().Unix(); l.lastLog.Swap(now) < now-60 {
			log.Printf("수집 포트: 허용 대역 밖의 접속을 거부했습니다 (%s)", c.RemoteAddr())
		}
		c.Close()
	}
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// sameOrigin rejects cross-site state-changing requests from browsers (CSRF).
// SameSite=Strict cookies already block most cases; this is the second layer.
func (s *Server) sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unsafe := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
		if unsafe {
			if origin := r.Header.Get("Origin"); origin != "" && !s.allowedOrigin(origin, r) {
				writeErr(w, http.StatusForbidden, "허용되지 않은 출처의 요청입니다")
				return
			}
			if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				writeErr(w, http.StatusForbidden, "허용되지 않은 출처의 요청입니다")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) allowedOrigin(origin string, r *http.Request) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if s.cfg.PublicURL != "" {
		if p, err := url.Parse(s.cfg.PublicURL); err == nil && strings.EqualFold(p.Host, u.Host) {
			return true
		}
	}
	return strings.EqualFold(u.Host, r.Host)
}

// CloseStreams ends the live (SSE) streams so an HTTP shutdown need not
// wait for them.
func (s *Server) CloseStreams() { s.doneOnce.Do(func() { close(s.done) }) }

// RunBackground runs the writer and periodic jobs until ctx ends. Cancel ctx
// only after the HTTP server has stopped taking pushes: the final flush
// happens here, after which nothing is stored.
func (s *Server) RunBackground(ctx context.Context) {
	// The writer outlives ctx so it can store the final partial buckets.
	writerCtx, stopWriter := context.WithCancel(context.Background())
	writerDone := make(chan struct{})
	go func() {
		s.agg.RunWriter(writerCtx, s.db)
		close(writerDone)
	}()

	sweep := time.NewTicker(5 * time.Second)
	// last_seen and static/disk info: rarely needed after a crash, so not
	// worth a DB write every few seconds (a clean stop persists everything).
	persist := time.NewTicker(5 * time.Minute)
	defer sweep.Stop()
	defer persist.Stop()

	// Catch up hours missed while the server was down, then hourly. On ctx
	// they stop (the next start carries on), so the final flush below does
	// not wait for a purge.
	go s.hourly(ctx, time.Now())
	// Queued webhook messages get a last try on shutdown: wait for it.
	notifierDone := make(chan struct{})
	go func() {
		s.alerts.RunNotifier(ctx)
		close(notifierDone)
	}()
	// Alerts write to the DB; on their own loop so a slow DB cannot hold
	// up the metric sweep.
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				s.alerts.Evaluate(now)
			}
		}
	}()
	s.nas.startAll(ctx)
	nextHour := time.Now().Truncate(time.Hour).Add(time.Hour + hourlyAt)
	hourly := time.NewTimer(time.Until(nextHour))
	defer hourly.Stop()

	for {
		select {
		case <-ctx.Done():
			s.CloseStreams()
			s.agg.Sweep(time.Now(), true) // flush partial buckets
			s.state.Persist(context.Background(), s.db)
			stopWriter() // drains everything queued, then writes it
			<-writerDone
			<-notifierDone
			return
		case now := <-sweep.C:
			s.agg.Sweep(now, false)
		case <-persist.C:
			s.state.Persist(ctx, s.db)
		case now := <-hourly.C:
			go s.hourly(ctx, now)
			hourly.Reset(time.Until(now.Truncate(time.Hour).Add(time.Hour + hourlyAt)))
		}
	}
}

// hourlyAt: the hourly job runs this long after each full hour, after the
// writer's first two flushes of the hour, so the last minute of the
// previous hour is stored even for a host whose clock is a little behind.
const hourlyAt = 2 * time.Minute

func (s *Server) hourly(ctx context.Context, now time.Time) {
	if !s.hourlyOn.CompareAndSwap(false, true) {
		return // the next run catches up
	}
	defer s.hourlyOn.Store(false)
	rctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	catchUpRollups(rctx, s.db, now)
	cancel()
	dctx, cancel := context.WithTimeout(ctx, time.Minute)
	s.writeDisks(dctx, now)
	cancel()
	pctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	PurgeOld(pctx, s.db, now, 5*time.Minute)
	cancel()
}

// catchUpRollups rolls up every hour from the newest stored 1 h row (rolled
// again: its last minutes may have come in after it) to the previous hour,
// at most a week back. After a long outage nothing is skipped; normally
// this is the last two hours.
func catchUpRollups(ctx context.Context, db *Store, now time.Time) {
	cur := now.Truncate(time.Hour).Unix()
	from := cur - 2*3600
	lo := cur - 7*24*3600
	var newest, first sql.NullInt64
	if err := db.QueryRowContext(ctx, "SELECT MAX(ts) FROM host_1h").Scan(&newest); err == nil && newest.Valid && newest.Int64 > lo {
		lo = newest.Int64
	}
	// Start where 1 min data is: no empty hours after an idle stretch.
	if err := db.QueryRowContext(ctx, "SELECT MIN(ts) FROM host_1m WHERE ts >= ?", lo).Scan(&first); err == nil && first.Valid {
		from = min(from, first.Int64-first.Int64%3600)
	}
	for h := from; h < cur; h += 3600 {
		if err := RollupHour(ctx, db, h); err != nil {
			log.Printf("1시간 집계 실패: %v", err)
			return
		}
	}
}

// writeDisks records disk usage of hosts that are online, in one
// transaction (an offline host would only repeat its last values).
func (s *Server) writeDisks(ctx context.Context, now time.Time) {
	cur := now.Truncate(time.Hour).Unix()
	var args []any
	for id, disks := range s.state.SnapshotDisks(now) {
		for _, d := range disks {
			if d.Total > 0 { // a crashed NAS volume may have no size
				args = append(args, id, d.Mount, cur, d.Used, d.Total)
			}
		}
	}
	if len(args) == 0 {
		return
	}
	const cols = 5
	err := withTx(ctx, s.db, func(tx *sql.Tx) error {
		for len(args) > 0 {
			n := min(len(args), maxStmtVars/cols*cols)
			q := "INSERT INTO disk_1h (host_id, mount, ts, used, total) VALUES " +
				strings.TrimSuffix(strings.Repeat("(?,?,?,?,?),", n/cols), ",") + s.db.upsertTail([]string{"used", "total"})
			if _, err := tx.ExecContext(ctx, q, args[:n]...); err != nil {
				return err
			}
			args = args[n:]
		}
		return nil
	})
	if err != nil {
		log.Printf("디스크 사용량 기록 실패: %v", err)
	}
}

// agentFiles are the only names /downloads/ will serve.
var agentFiles = []string{
	"monitoring-agent-linux-amd64", "monitoring-agent-linux-arm64",
	"monitoring-agent-linux-armv7", // 32-bit Raspberry Pi OS (GOARM=7)
	"monitoring-agent-darwin-arm64", "monitoring-agent-darwin-amd64",
	"monitoring-agent-windows-amd64.exe",
}

func (s *Server) availableDownloads() []string {
	var out []string
	for _, f := range agentFiles {
		if st, err := os.Stat(filepath.Join(s.cfg.Downloads, f)); err == nil && st.Mode().IsRegular() {
			out = append(out, f)
		}
	}
	return out
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if !slices.Contains(agentFiles, name) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeFile(w, r, filepath.Join(s.cfg.Downloads, name))
}
