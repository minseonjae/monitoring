package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"monitoring/internal/proto"
)

type pushEnv struct {
	t     *testing.T
	srv   *Server
	id    string
	key   []byte
	clock int64
}

// newPushEnv is a server with one enrolled agent host; pushes go straight
// to the handler (no TLS).
func newPushEnv(t *testing.T) *pushEnv {
	t.Helper()
	ctx := context.Background()
	db, err := OpenStore(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "p.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	id, key := newUUID(), proto.SigningKey("secret")
	if _, err := db.ExecContext(ctx, "INSERT INTO hosts (id, name, secret_hash, created_at) VALUES (?, 'h', ?, 0)", id, key); err != nil {
		t.Fatal(err)
	}
	st, err := LoadState(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	al, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(Config{}, db, st, al)
	if err := srv.InitAgentTLS(ctx); err != nil {
		t.Fatal(err)
	}
	return &pushEnv{t: t, srv: srv, id: id, key: key}
}

// send signs body as given (compressed or not) and posts it.
func (e *pushEnv) send(body []byte, encoding string, sigTS int64) *httptest.ResponseRecorder {
	e.t.Helper()
	if sigTS == 0 {
		e.clock = max(time.Now().UnixMilli(), e.clock+1)
		sigTS = e.clock
	}
	req := httptest.NewRequest("POST", proto.PathPush, bytes.NewReader(body))
	req.Header.Set(proto.HdrHost, e.id)
	req.Header.Set(proto.HdrTime, strconv.FormatInt(sigTS, 10))
	req.Header.Set(proto.HdrSig, hex.EncodeToString(proto.Sign(e.key, proto.SignMessage("POST", proto.PathPush, sigTS, body))))
	if encoding != "" {
		req.Header.Set("Content-Encoding", encoding)
	}
	rec := httptest.NewRecorder()
	e.srv.handlePush(rec, req)
	return rec
}

func (e *pushEnv) push(p proto.Push) *httptest.ResponseRecorder {
	e.t.Helper()
	body, _ := json.Marshal(p)
	return e.send(body, "", 0)
}

func gz(b []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(b)
	zw.Close()
	return buf.Bytes()
}

// Gzip bodies: the signature covers the compressed bytes; the server says
// it accepts gzip; output is bounded.
func TestPushGzip(t *testing.T) {
	e := newPushEnv(t)
	plain, _ := json.Marshal(proto.Push{Samples: []proto.Sample{{TS: time.Now().UnixMilli(), CPU: 42}}})
	rec := e.push(proto.Push{Samples: []proto.Sample{{TS: time.Now().Add(-time.Second).UnixMilli()}}})
	var resp proto.PushResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != 200 || !resp.Gzip {
		t.Fatalf("plain push: %d %s", rec.Code, rec.Body)
	}
	if rec := e.send(gz(plain), "gzip", 0); rec.Code != 200 {
		t.Fatalf("gzip push: %d %s", rec.Code, rec.Body)
	}
	if d, _ := e.srv.state.Detail(e.id, time.Now()); d.Sample == nil || d.Sample.CPU != 42 {
		t.Fatal("gzip push not ingested")
	}

	// A signature over the uncompressed body does not verify.
	ts := max(time.Now().UnixMilli(), e.clock+1)
	e.clock = ts
	req := httptest.NewRequest("POST", proto.PathPush, bytes.NewReader(gz(plain)))
	req.Header.Set(proto.HdrHost, e.id)
	req.Header.Set(proto.HdrTime, strconv.FormatInt(ts, 10))
	req.Header.Set(proto.HdrSig, hex.EncodeToString(proto.Sign(e.key, proto.SignMessage("POST", proto.PathPush, ts, plain))))
	req.Header.Set("Content-Encoding", "gzip")
	rec = httptest.NewRecorder()
	e.srv.handlePush(rec, req)
	if rec.Code != 401 {
		t.Fatalf("signature over the plain body accepted: %d", rec.Code)
	}

	// A small body that unpacks past the limit.
	bomb := gz(bytes.Repeat([]byte(" "), maxPushPlain+1))
	if len(bomb) > maxPushBytes {
		t.Fatalf("test bomb too big: %d", len(bomb))
	}
	if rec := e.send(bomb, "gzip", 0); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("gzip bomb: %d", rec.Code)
	}
	if rec := e.send([]byte("not gzip"), "gzip", 0); rec.Code != http.StatusBadRequest {
		t.Fatalf("broken gzip: %d", rec.Code)
	}
	if rec := e.send(plain, "br", 0); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("unknown encoding: %d", rec.Code)
	}
}

func TestCheckShape(t *testing.T) {
	ok := []string{
		`{"samples":[{"ts":1,"cores":[1,2,3],"containers":[{"name":"a,b[{"}]}]}`,
		`{"static":{"nics":[{"addrs":["10.0.0.1/24"]}]},"samples":[]}`,
		`{"s":"\"[[[[[[[[[[["}`,
	}
	for _, s := range ok {
		if err := checkShape([]byte(s)); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	bad := []string{
		strings.Repeat("[", shapeDepth+1),
		"[" + strings.Repeat("0,", shapeArray) + "0]",
		"[" + strings.Repeat("{},", 3000) + "{}]",
	}
	for i, s := range bad {
		if i == 2 {
			// Many objects spread over arrays below the per-array limit.
			s = `{"a":[` + strings.Repeat("["+strings.Repeat("{},", 1000)+"{}],", shapeObjects/1000) + "[]]}"
		}
		if err := checkShape([]byte(s)); err == nil {
			t.Fatalf("bad shape %d accepted", i)
		}
	}
	// A sample of a big host stays far inside.
	smp := proto.Sample{TS: 1, Cores: make([]float64, maxCores), Containers: make([]proto.Container, maxContainers)}
	big, _ := json.Marshal(proto.Push{Samples: []proto.Sample{smp, smp, smp}})
	if err := checkShape(big); err != nil {
		t.Fatalf("big host rejected: %v", err)
	}
}

func TestSanitizeCaps(t *testing.T) {
	s := proto.Sample{
		Cores:      make([]float64, maxCores+5),
		Temps:      make([]proto.Sensor, maxItems+1),
		Containers: make([]proto.Container, maxContainers+1),
		Disks:      []proto.DiskUsage{{Mount: "/mnt/\x1b[31mred\nline", Problem: strings.Repeat("고", 100)}},
		Smart:      []proto.Smart{{Device: "sda", Note: "a\nb"}},
		DockerErr:  strings.Repeat("é", 600),
	}
	s.Containers[0] = proto.Container{Name: "web\r\n2026/01/01 forged", Image: strings.Repeat("x", 300), CPU: -1}
	sanitizeSample(&s)
	if len(s.Cores) != maxCores || len(s.Temps) != maxItems || len(s.Containers) != maxContainers {
		t.Fatalf("caps: cores %d temps %d containers %d", len(s.Cores), len(s.Temps), len(s.Containers))
	}
	c := s.Containers[0]
	if c.Name != "web2026/01/01 forged" || len([]rune(c.Image)) != 255 || c.CPU != 0 {
		t.Fatalf("container: %q %d %v", c.Name, len(c.Image), c.CPU)
	}
	if len([]rune(s.Disks[0].Problem)) != 64 || s.Smart[0].Note != "ab" {
		t.Fatalf("states: %q %q", s.Disks[0].Problem, s.Smart[0].Note)
	}
	if s.Disks[0].Mount != "/mnt/[31mredline" || len([]rune(s.DockerErr)) != 512 {
		t.Fatalf("strings: %q %d", s.Disks[0].Mount, len([]rune(s.DockerErr)))
	}
	st := proto.Static{Hostname: "a\x00b", NICs: make([]proto.NICInfo, maxItems+1), CPUThreads: -3, LPCores: make([]int, maxCores+1)}
	st.NICs[0].Addrs = make([]string, 100)
	sanitizeStatic(&st)
	if st.Hostname != "ab" || len(st.NICs) != maxItems || len(st.NICs[0].Addrs) != 64 || st.CPUThreads != 0 || len(st.LPCores) != maxCores {
		t.Fatalf("static: %q nics %d addrs %d threads %d lp %d", st.Hostname, len(st.NICs), len(st.NICs[0].Addrs), st.CPUThreads, len(st.LPCores))
	}
}

// A clock up to SignSkew ahead is stored (with the skew recorded), not
// silently dropped; samples outside the window are dropped.
func TestPushClockWindowAndSkew(t *testing.T) {
	e := newPushEnv(t)
	now := time.Now()
	ahead := now.Add(90 * time.Second).UnixMilli()
	rec := e.send(mustJSON(proto.Push{Samples: []proto.Sample{
		{TS: now.Add(-2 * time.Hour).UnixMilli()}, // too old
		{TS: ahead},
	}}), "", ahead+10)
	if rec.Code != 200 {
		t.Fatalf("push: %d %s", rec.Code, rec.Body)
	}
	h := e.srv.state.hosts[e.id]
	if len(h.ring) != 1 || h.ring[0].TS != ahead {
		t.Fatalf("ring: %+v", h.ring)
	}
	if h.skewMs > -89_000 || h.skewMs < -91_000 {
		t.Fatalf("skew %d ms, want about -90 s", h.skewMs)
	}
	if h.clockLogAt.IsZero() {
		t.Fatal("dropped sample not logged")
	}
	tooFar := time.Now().Add(proto.SignSkew + time.Minute).UnixMilli()
	e.send(mustJSON(proto.Push{Samples: []proto.Sample{{TS: tooFar}}}), "", 0)
	if n := len(h.ring); n != 1 {
		t.Fatalf("sample beyond SignSkew kept (%d in ring)", n)
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// Pushes are admitted before their body is read: at most maxPushInFlight
// per host; unknown hosts are refused outright.
func TestPushInFlightLimit(t *testing.T) {
	e := newPushEnv(t)
	var dones []func()
	for i := 0; i < maxPushInFlight; i++ {
		done, known := e.srv.state.beginPush(e.id)
		if !known || done == nil {
			t.Fatal("push not admitted")
		}
		dones = append(dones, done)
	}
	if rec := e.push(proto.Push{}); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("push over the in-flight limit: %d", rec.Code)
	}
	for _, d := range dones {
		d()
	}
	if rec := e.push(proto.Push{}); rec.Code != 200 {
		t.Fatalf("push after release: %d", rec.Code)
	}
	if _, known := e.srv.state.beginPush("nope"); known {
		t.Fatal("unknown host admitted")
	}
	req := httptest.NewRequest("POST", proto.PathPush, strings.NewReader("{}"))
	req.Header.Set(proto.HdrHost, e.id)
	req.Header.Set(proto.HdrTime, "1")
	req.Header.Set(proto.HdrSig, strings.Repeat("00", 32))
	req.ContentLength = maxPushBytes + 1
	rec := httptest.NewRecorder()
	e.srv.handlePush(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized Content-Length: %d", rec.Code)
	}
}

// While the DB writer is failing, pushes are shown live but answered 503
// so the agent keeps its samples; once the DB is back they are stored.
func TestPushBusyKeepsAgentBuffer(t *testing.T) {
	e := newPushEnv(t)
	e.srv.agg.busy.Store(busyRetry)
	ts := time.Now().UnixMilli()
	rec := e.push(proto.Push{Samples: []proto.Sample{{TS: ts, CPU: 7}}})
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != strconv.Itoa(busyRetry) {
		t.Fatalf("busy push: %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if d, _ := e.srv.state.Detail(e.id, time.Now()); d.Sample == nil || d.Sample.CPU != 7 || !d.Online {
		t.Fatal("busy push not shown live")
	}
	if len(e.srv.agg.buckets) != 0 {
		t.Fatal("busy push aggregated: the re-send would count twice")
	}
	// The installer's credential check (no samples) has nothing to store.
	if rec := e.send([]byte(`{"samples":[]}`), "", 0); rec.Code != http.StatusOK {
		t.Fatalf("empty push while busy: %d, want 200", rec.Code)
	}
	e.srv.agg.busy.Store(0)
	if rec := e.push(proto.Push{Samples: []proto.Sample{{TS: ts, CPU: 7}, {TS: ts + 1000, CPU: 8}}}); rec.Code != 200 {
		t.Fatalf("push after recovery: %d", rec.Code)
	}
	if b := e.srv.agg.buckets[bucketKey{host: e.id, secs: 60}]; b == nil || b.n != 2 {
		t.Fatalf("re-sent samples not aggregated: %+v", b)
	}
}

// The ring keeps only what Recent charts and is trimmed without copying
// it on every push.
func TestRingSlimAndTrim(t *testing.T) {
	st := &State{hosts: map[string]*hostState{}}
	h := &hostState{id: "h", dockerOn: true}
	st.hosts["h"] = h
	start := time.Now().Add(-2 * ringWindow)
	reallocs, lastCap := 0, 0
	for i := 0; i < 3000; i++ {
		ts := start.Add(time.Duration(i) * time.Second)
		st.Ingest("h", &proto.Push{Samples: []proto.Sample{{TS: ts.UnixMilli(), Cores: []float64{1},
			Containers: []proto.Container{{ID: "abc", Name: "web", Image: "nginx", State: "running", CPU: 1}, {Name: "old", State: "exited"}}}}}, ts)
		if c := cap(h.ring); c > lastCap {
			reallocs++
		}
		lastCap = cap(h.ring)
	}
	if n := len(h.ring); n > int(ringWindow/time.Second)+1 || n > ringMax {
		t.Fatalf("ring holds %d samples", n)
	}
	if reallocs > 60 {
		t.Fatalf("ring reallocated %d times in 3000 pushes", reallocs)
	}
	for i := 1; i < len(h.ring); i++ {
		if h.ring[i].TS <= h.ring[i-1].TS {
			t.Fatal("ring not sorted")
		}
	}
	r := h.ring[len(h.ring)-1]
	if len(r.Cores) != 0 || len(r.Containers) != 1 || r.Containers[0].ID != "" || r.Containers[0].Image != "" || r.Containers[0].Name != "web" {
		t.Fatalf("ring entry not slim: %+v", r)
	}
	if h.last == nil || len(h.last.Containers) != 2 || h.last.Containers[0].Image != "nginx" {
		t.Fatal("latest sample lost its full container list")
	}
	if rs, _ := st.Recent("h", ""); len(rs.Containers["web"].CPU) != len(h.ring) {
		t.Fatal("Recent lost the container series")
	}
}

// A rotated secret is offered to the agent only once it is stored.
func TestPendingSecretHeldUntilStored(t *testing.T) {
	e := newPushEnv(t)
	if err := e.srv.state.holdPendingSecret(e.id, "next"); err != nil {
		t.Fatal(err)
	}
	var resp proto.PushResponse
	json.Unmarshal(e.push(proto.Push{}).Body.Bytes(), &resp)
	if resp.NewSecret != "" {
		t.Fatal("held secret offered before it was stored")
	}
	if err := e.srv.state.holdPendingSecret(e.id, "other"); err != errKeyPending {
		t.Fatalf("second rotation: %v", err)
	}
	e.srv.state.releasePendingSecret(e.id, "next")
	json.Unmarshal(e.push(proto.Push{}).Body.Bytes(), &resp)
	if resp.NewSecret != "next" {
		t.Fatal("released secret not offered")
	}
	e.srv.state.clearPendingSecret(e.id, "next")
	if h := e.srv.state.hosts[e.id]; h.pendingSecret != "" || h.pendingHeld {
		t.Fatal("not cleared")
	}
}

// The rotate-key handler stores the new secret before the agent sees it.
func TestRotateKeyOffersStoredSecret(t *testing.T) {
	e := newPushEnv(t)
	req := httptest.NewRequest("POST", "/api/hosts/"+e.id+"/rotate-key", nil)
	req.SetPathValue("id", e.id)
	rec := httptest.NewRecorder()
	e.srv.handleRotateKey(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate: %d %s", rec.Code, rec.Body)
	}
	var stored string
	if err := e.srv.db.QueryRow("SELECT pending_secret FROM hosts WHERE id=?", e.id).Scan(&stored); err != nil || stored == "" {
		t.Fatalf("pending secret not stored: %q %v", stored, err)
	}
	var resp proto.PushResponse
	json.Unmarshal(e.push(proto.Push{}).Body.Bytes(), &resp)
	if resp.NewSecret != stored {
		t.Fatalf("offered %q, stored %q", resp.NewSecret, stored)
	}
}

// Persist writes only hosts with something new, in one transaction.
func TestPersistSkipsUnchanged(t *testing.T) {
	e := newPushEnv(t)
	ctx := context.Background()
	e.push(proto.Push{Static: &proto.Static{Hostname: "box"}, Samples: []proto.Sample{{TS: time.Now().UnixMilli()}}})
	e.srv.state.Persist(ctx, e.srv.db)
	var seen int64
	var static string
	if err := e.srv.db.QueryRow("SELECT last_seen, static_json FROM hosts WHERE id=?", e.id).Scan(&seen, &static); err != nil {
		t.Fatal(err)
	}
	if seen == 0 || !strings.Contains(static, `"box"`) {
		t.Fatalf("not persisted: %d %s", seen, static)
	}
	h := e.srv.state.hosts[e.id]
	if h.savedSeen != seen || h.staticDirty {
		t.Fatal("persist state not updated")
	}
	// Nothing new: no write (a changed row would show the marker).
	e.srv.db.Exec("UPDATE hosts SET last_seen=1 WHERE id=?", e.id)
	e.srv.state.Persist(ctx, e.srv.db)
	if err := e.srv.db.QueryRow("SELECT last_seen FROM hosts WHERE id=?", e.id).Scan(&seen); err != nil || seen != 1 {
		t.Fatalf("unchanged host written again: %d", seen)
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error { d.deadline = t; return nil }

// Dashboard responses get a write deadline, except the SSE stream (it sets
// its own per write).
func TestWriteDeadlines(t *testing.T) {
	h := writeDeadlines(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for p, want := range map[string]time.Duration{"/api/events": 0, "/api/hosts": time.Minute, "/downloads/x": 5 * time.Minute} {
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder(), deadline: time.Now()} // stale one from a kept-alive connection
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if want == 0 {
			if !rec.deadline.IsZero() {
				t.Fatalf("%s: deadline not cleared", p)
			}
			continue
		}
		if d := time.Until(rec.deadline); d < want-time.Minute/2 || d > want {
			t.Fatalf("%s deadline in %v, want %v", p, d, want)
		}
	}
}
