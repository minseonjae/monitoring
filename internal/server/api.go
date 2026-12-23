package server

import (
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// ---- auth endpoints --------------------------------------------------------

func (s *Server) handleAuthState(w http.ResponseWriter, r *http.Request) {
	n, err := s.auth.userCount(r.Context())
	if err != nil {
		s.internalError(w, "auth state", err)
		return
	}
	out := map[string]any{"setup_required": n == 0}
	if c, err := r.Cookie(sessionCookie); err == nil {
		u, err := s.auth.sessionUser(r.Context(), c.Value)
		if err != nil {
			// Not "signed out": the dashboard would send the user to login.
			s.logf("세션 확인 실패: %v", err)
			writeErr(w, http.StatusServiceUnavailable, errDBUnavailable)
			return
		}
		if u != nil {
			out["username"] = u.Username
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if err := decodeJSON(w, r, maxSmallBytes, &c); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validCredentials(c.Username, c.Password); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := s.auth.CreateFirstUser(r.Context(), c.Username, c.Password)
	switch {
	case errors.Is(err, errAccountExists):
		writeErr(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		s.internalError(w, "setup", err)
		return
	}
	tok, err := s.auth.newSession(r.Context(), id)
	if err != nil {
		s.internalError(w, "session", err)
		return
	}
	s.auth.setCookie(w, r, tok, int(sessionTTL.Seconds()))
	s.logf("관리자 계정 생성: %q", c.Username)
	writeJSON(w, http.StatusOK, map[string]string{"username": c.Username})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if err := decodeJSON(w, r, maxSmallBytes, &c); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ip := s.auth.clientIP(r)
	var device string
	if dc, err := r.Cookie(deviceCookie); err == nil {
		device = dc.Value
	}
	tok, err := s.auth.Login(r.Context(), ip, c.Username, c.Password, device)
	switch {
	case errors.Is(err, errLocked):
		writeErr(w, http.StatusTooManyRequests, err.Error())
		return
	case errors.Is(err, errBadLogin):
		s.logf("로그인 실패: %q from %s", c.Username, ip)
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	case err != nil:
		s.internalError(w, "login", err)
		return
	}
	s.auth.setCookie(w, r, tok, int(sessionTTL.Seconds()))
	s.auth.setDeviceCookie(w, r, c.Username)
	writeJSON(w, http.StatusOK, map[string]string{"username": c.Username})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.auth.Logout(r.Context(), c.Value)
	}
	s.auth.setCookie(w, r, "", -1)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := decodeJSON(w, r, maxSmallBytes, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	u := userFrom(r)
	if err := s.auth.VerifyPassword(r.Context(), s.auth.clientIP(r), u.Username, req.Current); err != nil {
		writeErr(w, http.StatusBadRequest, "현재 비밀번호가 올바르지 않습니다")
		return
	}
	if err := s.auth.SetPassword(r.Context(), u.Username, req.New); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// All sessions were revoked; issue a fresh one for this browser.
	var id int64
	_ = s.db.QueryRowContext(r.Context(), "SELECT id FROM users WHERE username=?", u.Username).Scan(&id)
	if tok, err := s.auth.newSession(r.Context(), id); err == nil {
		s.auth.setCookie(w, r, tok, int(sessionTTL.Seconds()))
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---- hosts -----------------------------------------------------------------

func (s *Server) handleHosts(w http.ResponseWriter, r *http.Request) {
	writeJSONGz(w, r, http.StatusOK, s.state.Overview(time.Now()))
}

func (s *Server) handleHost(w http.ResponseWriter, r *http.Request) {
	d, ok := s.state.Detail(r.PathValue("id"), time.Now())
	if !ok {
		writeErr(w, http.StatusNotFound, "호스트가 없습니다")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// handleRecent: GET /api/hosts/{id}/recent seeds the live charts from the
// in-memory window.
//
//	?lite=1          only ts, cpu, mem of the newest points (overview cards)
//	?container=NAME  only that container's series (container page)
func (s *Server) handleRecent(w http.ResponseWriter, r *http.Request) {
	id, q := r.PathValue("id"), r.URL.Query()
	var v any
	var ok bool
	if q.Get("lite") == "1" {
		v, ok = s.state.RecentLite(id)
	} else {
		v, ok = s.state.Recent(id, q.Get("container"))
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "호스트가 없습니다")
		return
	}
	writeJSONGz(w, r, http.StatusOK, v)
}

func (s *Server) handleRename(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(w, r, maxSmallBytes, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		writeErr(w, http.StatusBadRequest, "이름은 1~64자여야 합니다")
		return
	}
	id := r.PathValue("id")
	if !s.state.rename(id, name) {
		writeErr(w, http.StatusNotFound, "호스트가 없습니다")
		return
	}
	if _, err := s.db.ExecContext(r.Context(), "UPDATE hosts SET name=? WHERE id=?", name, id); err != nil {
		s.internalError(w, "rename", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleSetDocker: PUT /api/hosts/{id}/docker {"enabled": bool} adds or
// removes the host on the Docker page. The agent learns it from its next
// push reply; history is kept.
func (s *Server) handleSetDocker(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, maxSmallBytes, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id := r.PathValue("id")
	d, ok := s.state.Detail(id, time.Now())
	if !ok {
		writeErr(w, http.StatusNotFound, "호스트가 없습니다")
		return
	}
	if req.Enabled && (d.Source != "" || d.Static == nil || !d.Static.Docker) {
		writeErr(w, http.StatusBadRequest, "이 호스트에서는 Docker가 감지되지 않았습니다")
		return
	}
	on := 0
	if req.Enabled {
		on = 1
	}
	if _, err := s.db.ExecContext(r.Context(), "UPDATE hosts SET docker_on=? WHERE id=?", on, id); err != nil {
		s.internalError(w, "set docker", err)
		return
	}
	s.state.setDocker(id, req.Enabled)
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": req.Enabled})
}

func (s *Server) handleDeleteHost(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	res, err := s.db.ExecContext(r.Context(), "DELETE FROM hosts WHERE id=?", id)
	if err != nil {
		s.internalError(w, "delete host", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusNotFound, "호스트가 없습니다")
		return
	}
	// Revoke first so the agent is rejected immediately, then clean up its
	// history in the background in small batches.
	s.nas.stop(id)
	_, _ = s.db.ExecContext(r.Context(), "DELETE FROM nas WHERE host_id=?", id)
	s.state.remove(id)
	s.agg.Forget(id)
	s.logf("호스트 삭제: %s", id)
	go purgeHost(context.Background(), s.db, id)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func purgeHost(ctx context.Context, db *Store, id string) {
	for _, t := range []string{"host_10s", "host_1m", "host_1h", "container_10s", "container_1m", "container_1h", "disk_1h", "alerts"} {
		if err := db.deleteAll(ctx, 1<<20, t, "host_id = ?", id); err != nil {
			log.Printf("%s 삭제 실패 (%s): %v", t, id, err)
		}
	}
}

func (s *Server) handleEnrollToken(w http.ResponseWriter, r *http.Request) {
	tok, exp, err := CreateEnrollToken(r.Context(), s.db)
	if err != nil {
		s.internalError(w, "enroll token", err)
		return
	}
	server, pin := s.agentURL(r), s.AgentPin()
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      tok,
		"expires_at": exp.Unix(),
		"server":     server,
		"pin":        pin,
		"command":    fmt.Sprintf("sudo monitoring-agent install --server %s --pin %s --token %s", server, pin, tok),
		"downloads":  s.availableDownloads(),
		"sha256":     s.downloadHashes(),
	})
}

// ---- history ---------------------------------------------------------------

var historyRanges = map[string]struct {
	span  time.Duration
	table string
	step  int64
}{
	"1h":  {time.Hour, "10s", 10},
	"6h":  {6 * time.Hour, "1m", 60}, // 1-minute averages, like 24h: 360 points
	"24h": {24 * time.Hour, "1m", 60},
	"7d":  {7 * 24 * time.Hour, "1m", 60},
	"30d": {30 * 24 * time.Hour, "1h", 3600},
	"1y":  {365 * 24 * time.Hour, "1h", histDay}, // shorter steps draw day and night as one solid band
}

// histDay is the step of one point a day. Such points begin at midnight of
// the server's time zone (TZ), not of UTC.
const histDay = 86400

// historyMaxPoints bounds each series: more points than a chart can draw
// only cost transfer and parsing. Longer ranges are averaged into wider
// steps (7d: 7 min).
const historyMaxPoints = 1500

// historyStep is the output step for a range: the range's own step, or the
// smallest multiple of it that keeps the range within historyMaxPoints.
func historyStep(span time.Duration, tierStep int64) int64 {
	need := int64(span/time.Second) / historyMaxPoints
	if need <= tierStep {
		return tierStep
	}
	return (need + tierStep - 1) / tierStep * tierStep
}

var (
	historyHostCols = []string{"cpu", "cpu_max", "mem", "mem_max", "swap", "load1", "temp", "temp_max", "power", "disk_r", "disk_w", "net_rx", "net_tx"}
	historyCtrCols  = []string{"cpu", "cpu_max", "mem", "mem_max", "net_rx", "net_tx", "blk_r", "blk_w"}
)

// histAcc folds rows (in time order) into buckets of step seconds:
// averages for value columns, maxima for the *_max columns (an average
// would flatten the spikes they exist for).
type histAcc struct {
	step   int64
	isMax  []bool
	ts     []int64
	series [][]*float64

	open    bool
	start   int64
	sum, mx []float64
	n       []int
}

func newHistAcc(cols []string, step int64) *histAcc {
	a := &histAcc{step: step, isMax: make([]bool, len(cols)), ts: []int64{}, series: make([][]*float64, len(cols)),
		sum: make([]float64, len(cols)), mx: make([]float64, len(cols)), n: make([]int, len(cols))}
	for i, c := range cols {
		a.isMax[i] = strings.HasSuffix(c, "_max")
		a.series[i] = []*float64{}
	}
	return a
}

// histStart is the beginning of the point that ts belongs to.
func histStart(ts, step int64, loc *time.Location) int64 {
	if step < histDay {
		return ts - ts%step
	}
	y, m, d := time.Unix(ts, 0).In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc).Unix()
}

// add folds one row; nil values are unknown. vals is not kept.
func (a *histAcc) add(ts int64, vals []*float64) {
	start := histStart(ts, a.step, time.Local)
	if a.open && start != a.start {
		a.flush()
	}
	a.open, a.start = true, start
	for i, v := range vals {
		if v == nil {
			continue
		}
		if a.n[i] == 0 || *v > a.mx[i] {
			a.mx[i] = *v
		}
		a.sum[i] += *v
		a.n[i]++
	}
}

func (a *histAcc) flush() {
	if !a.open {
		return
	}
	a.ts = append(a.ts, a.start)
	for i := range a.series {
		var v *float64
		if a.n[i] > 0 {
			x := a.sum[i] / float64(a.n[i])
			if a.isMax[i] {
				x = a.mx[i]
			}
			v = &x
		}
		a.series[i] = append(a.series[i], v)
		a.sum[i], a.n[i] = 0, 0
	}
	a.open = false
}

// handleHistory: GET /api/hosts/{id}/history?range=24h[&container=NAME]
// Returns columns: {"step":60,"ts":[...],"cpu":[...],...}. For 1h the
// newest points come from memory: the DB writer lags behind by design.
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rg, ok := historyRanges[r.URL.Query().Get("range")]
	if !ok {
		writeErr(w, http.StatusBadRequest, "range는 1h, 6h, 24h, 7d, 30d, 1y 중 하나")
		return
	}
	step := historyStep(rg.span, rg.step)
	// The first point is a whole one too, not only what the range leaves of it.
	from := histStart(time.Now().Add(-rg.span).Unix(), step, time.Local)

	var cols []string
	var q string
	args := []any{id}
	name := r.URL.Query().Get("container")
	if name != "" {
		cols = historyCtrCols
		q = "SELECT ts," + strings.Join(cols, ",") + " FROM container_" + rg.table + " WHERE host_id=? AND name=? AND ts>=? ORDER BY ts"
		args = append(args, name)
	} else {
		cols = historyHostCols
		q = "SELECT ts," + strings.Join(cols, ",") + " FROM host_" + rg.table + " WHERE host_id=? AND ts>=? ORDER BY ts"
	}
	args = append(args, from)

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		s.internalError(w, "history", err)
		return
	}
	defer rows.Close()

	acc := newHistAcc(cols, step)
	scan := make([]any, len(cols)+1)
	var t int64
	scan[0] = &t
	vals := make([]sql.NullFloat64, len(cols))
	for i := range vals {
		scan[i+1] = &vals[i]
	}
	row := make([]*float64, len(cols))
	last := from - 1 // newest stored row
	for rows.Next() {
		if err := rows.Scan(scan...); err != nil {
			s.internalError(w, "history scan", err)
			return
		}
		for i := range vals {
			row[i] = nil
			if vals[i].Valid {
				row[i] = &vals[i].Float64
			}
		}
		acc.add(t, row)
		last = max(last, t)
	}
	if err := rows.Err(); err != nil {
		s.internalError(w, "history rows", err)
		return
	}
	if rg.table == "10s" {
		s.state.historyTail(id, name, last, acc.add)
	}
	acc.flush()

	out := map[string]any{"step": step, "ts": acc.ts}
	for i, c := range cols {
		out[c] = acc.series[i]
	}
	writeJSONGz(w, r, http.StatusOK, out)
}

// ---- helpers ---------------------------------------------------------------

func writeJSON(w http.ResponseWriter, code int, v any) { writeJSONBody(w, nil, code, v) }

// writeJSONGz is writeJSON for answers that can be large (history, chart
// seeds, host lists): gzip when the client accepts it and it is worth it.
func writeJSONGz(w http.ResponseWriter, r *http.Request, code int, v any) {
	writeJSONBody(w, r, code, v)
}

// gzipMin: smaller answers fit in a packet anyway.
const gzipMin = 1024

// gzWriters: a gzip writer holds ~800 KB of compressor state; reuse them
// instead of allocating one per answer (overview cards each fetch a seed).
var gzWriters = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed) // cheap on CPU, still ~5x smaller
	return zw
}}

func writeJSONBody(w http.ResponseWriter, r *http.Request, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		log.Printf("오류 (json): %v", err)
		code, b = http.StatusInternalServerError, []byte(`{"error":"서버 오류"}`)
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	// The dashboard server has no WriteTimeout (live streams set their own
	// per write): bound how long a client that stops reading holds this.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
	if r != nil && len(b) >= gzipMin && acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
		w.WriteHeader(code)
		zw := gzWriters.Get().(*gzip.Writer)
		zw.Reset(w)
		_, _ = zw.Write(b)
		_ = zw.Close()
		zw.Reset(io.Discard) // do not keep the response alive in the pool
		gzWriters.Put(zw)
		return
	}
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		enc, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			return strings.ReplaceAll(strings.TrimSpace(q), " ", "") != "q=0"
		}
	}
	return false
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	open, recent, err := s.alerts.List(r.Context(), 200)
	if err != nil {
		s.internalError(w, "alerts", err)
		return
	}
	if open == nil {
		open = []AlertView{}
	}
	if recent == nil {
		recent = []AlertView{}
	}
	writeJSONGz(w, r, http.StatusOK, map[string]any{"open": open, "recent": recent})
}

// maskedRules is what the API shows: the webhook URL carries its secret
// token, so only its host is shown (see maskWebhook).
func (s *Server) maskedRules() AlertRules {
	rules := s.alerts.Rules()
	rules.Webhook = maskWebhook(rules.Webhook)
	return rules
}

func (s *Server) handleGetRules(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.maskedRules())
}

func (s *Server) handlePutRules(w http.ResponseWriter, r *http.Request) {
	var rules AlertRules
	if err := decodeJSON(w, r, maxSmallBytes, &rules); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rules.Webhook = unmaskWebhook(rules.Webhook, s.alerts.Rules().Webhook) // mask sent back: unchanged
	if err := rules.validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.alerts.SetRules(r.Context(), rules); err != nil {
		s.internalError(w, "alert rules", err)
		return
	}
	writeJSON(w, http.StatusOK, s.maskedRules())
}

// handleTestWebhook posts a test message to the given (unsaved) address.
func (s *Server) handleTestWebhook(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Webhook string `json:"webhook"`
	}
	if err := decodeJSON(w, r, maxSmallBytes, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	probe := AlertRules{Webhook: unmaskWebhook(req.Webhook, s.alerts.Rules().Webhook)}
	if err := probe.validate(); err != nil || probe.Webhook == "" {
		msg := "웹훅 주소는 http(s)://로 시작해야 합니다"
		if err != nil {
			msg = err.Error()
		}
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := s.alerts.post(ctx, probe.Webhook, "🔔 [테스트] 모니터링 알림 연결 확인"); err != nil {
		s.logf("웹훅 테스트 실패: %v", redactURLError(err))
		writeErr(w, http.StatusBadGateway, "전송 실패: "+webhookErrText(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
