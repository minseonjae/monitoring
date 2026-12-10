package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"monitoring/internal/proto"
)

func TestAlerts(t *testing.T) {
	ctx := context.Background()
	db, err := OpenStore(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "a.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var mu sync.Mutex
	var got []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 2048)
		n, _ := r.Body.Read(buf)
		mu.Lock()
		got = append(got, string(buf[:n]))
		mu.Unlock()
	}))
	defer hook.Close()

	st := &State{hosts: map[string]*hostState{}}
	h := &hostState{id: "h1", name: "xeon", static: &proto.Static{MemTotal: 100}, dockerOn: true, refreshed: true}
	st.hosts["h1"] = h
	a, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	a.started = t0.Add(-time.Hour) // the server has been up for a while
	r := defaultRules()
	r.ForSec, r.Webhook = 10, hook.URL
	if err := a.SetRules(ctx, r); err != nil {
		t.Fatal(err)
	}
	nctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go a.RunNotifier(nctx)

	set := func(at time.Time, cpu float64, ctrs ...proto.Container) {
		st.mu.Lock()
		h.lastSeen = at
		h.last = &proto.Sample{CPU: cpu, MemUsed: 10, Containers: ctrs}
		st.mu.Unlock()
	}
	cur := a // the alerter of the running "process"
	open := func() map[string]bool {
		o, _, err := cur.List(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, v := range o {
			m[v.Kind+":"+v.Target] = true
		}
		return m
	}
	web := proto.Container{Name: "web", State: "running"}

	// A one-off job that runs briefly and exits is not an alert.
	job := proto.Container{Name: "job", State: "running"}
	set(t0.Add(-5*time.Minute), 10, web, job)
	a.Evaluate(t0.Add(-5 * time.Minute))
	job.State = "exited"
	for _, at := range []time.Duration{-4*time.Minute - 50*time.Second, -4*time.Minute - 30*time.Second} {
		set(t0.Add(at), 10, web, job)
		a.Evaluate(t0.Add(at))
	}
	if len(open()) != 0 {
		t.Fatal("short job raised an alert")
	}

	set(t0, 95, web)
	a.Evaluate(t0)
	if len(open()) != 0 {
		t.Fatal("CPU alert fired before for_sec")
	}
	set(t0.Add(11*time.Second), 96, web)
	a.Evaluate(t0.Add(11 * time.Second))
	if !open()["cpu:"] {
		t.Fatal("CPU alert did not fire after for_sec")
	}
	// Hysteresis: 87% is below 90 but above 85, so still open.
	set(t0.Add(15*time.Second), 87, web)
	a.Evaluate(t0.Add(15 * time.Second))
	if !open()["cpu:"] {
		t.Fatal("CPU alert resolved inside hysteresis band")
	}
	// Container stops: fires at once. CPU drops: resolves.
	stopped := proto.Container{Name: "web", State: "exited"}
	set(t0.Add(20*time.Second), 10, stopped)
	a.Evaluate(t0.Add(20 * time.Second))
	if open()["container:web"] {
		t.Fatal("container alert fired before the stop grace period")
	}
	set(t0.Add(36*time.Second), 10, stopped)
	a.Evaluate(t0.Add(36 * time.Second))
	if o := open(); o["cpu:"] || !o["container:web"] {
		t.Fatalf("want only container alert, got %v", o)
	}
	if h.alerts == nil || !strings.Contains(h.alerts[0], "web") {
		t.Fatalf("alerts not published to host: %v", h.alerts)
	}

	// Restart at +38 s, as LoadState leaves it: last_seen from the DB, no
	// sample, S.M.A.R.T. not re-sent. Open alerts carry over; nothing is
	// resolved or re-fired before the host reports again.
	st.mu.Lock()
	h.last, h.refreshed, h.lastSeen = nil, false, t0.Add(36*time.Second).Truncate(time.Second)
	st.mu.Unlock()
	a2, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	a2.started = t0.Add(38 * time.Second)
	cur = a2
	sent := func() []string { // what a2 would post (it has no notifier)
		var out []string
		for len(a2.notify) > 0 {
			out = append(out, <-a2.notify)
		}
		return out
	}
	a2.Evaluate(t0.Add(40 * time.Second))
	if o := open(); !o["container:web"] {
		t.Fatalf("restart resolved the container alert: %v", o)
	}
	// It reports again, the container still stopped: the same alert goes on.
	set(t0.Add(41*time.Second), 10, stopped)
	a2.Evaluate(t0.Add(42 * time.Second))
	// A Docker error says nothing about the containers.
	st.mu.Lock()
	h.lastSeen, h.last = t0.Add(43*time.Second), &proto.Sample{CPU: 10, MemUsed: 10, DockerErr: "socket gone"}
	st.mu.Unlock()
	a2.Evaluate(t0.Add(43 * time.Second))
	_, recent, _ := a2.List(ctx, 100)
	if o := open(); len(recent) != 2 || !o["container:web"] {
		t.Fatalf("restart re-fired or resolved: %d rows, open %v", len(recent), o)
	}
	if msgs := sent(); len(msgs) != 0 {
		t.Fatalf("webhook after restart: %q", msgs)
	}
	// Gone from the list (an agent restart looks like this for one
	// sample): kept for a moment, then resolved as removed.
	set(t0.Add(45*time.Second), 10)
	a2.Evaluate(t0.Add(45 * time.Second))
	if o := open(); !o["container:web"] {
		t.Fatal("container missing for one round was resolved")
	}
	set(t0.Add(80*time.Second), 10)
	a2.Evaluate(t0.Add(80 * time.Second))
	if o, _, _ := a2.List(ctx, 100); len(o) != 0 {
		t.Fatalf("container removal did not resolve: %v", o)
	}
	if msgs := sent(); len(msgs) != 1 || !strings.Contains(msgs[0], "[해소] xeon: 컨테이너 web") {
		t.Fatalf("resolve message: %q", msgs)
	}
	// Then the host goes offline.
	a2.Evaluate(t0.Add(80*time.Second + 61*time.Second))
	o, _, _ := a2.List(ctx, 100)
	if len(o) != 1 || o[0].Kind != "offline" {
		t.Fatalf("offline alert missing: %v", o)
	}

	time.Sleep(300 * time.Millisecond) // webhook delivery from a (a2 has no notifier)
	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(got, "\n")
	for _, want := range []string{"[경고] xeon: CPU", "[해소] xeon: CPU", "[경고] xeon: 컨테이너 web"} {
		if !strings.Contains(joined, want) {
			t.Errorf("webhook missing %q in:\n%s", want, joined)
		}
	}
}

func newTestAlerter(t *testing.T) (*Alerter, *State, *Store) {
	t.Helper()
	ctx := context.Background()
	db, err := OpenStore(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "a.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st := &State{hosts: map[string]*hostState{}}
	a, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	return a, st, db
}

// After a restart nothing fires or resolves on data from before it.
func TestAlertStartupGrace(t *testing.T) {
	ctx := context.Background()
	_, st, db := newTestAlerter(t)
	start := time.Now()
	// down: silent since 10 min before the restart. back: reported 5 s
	// before it, with an open CPU and S.M.A.R.T. alert.
	st.hosts["down"] = &hostState{id: "down", name: "down", lastSeen: start.Add(-10 * time.Minute)}
	st.hosts["back"] = &hostState{id: "back", name: "back", lastSeen: start.Add(-5 * time.Second), static: &proto.Static{MemTotal: 100}}
	for _, k := range []alertKey{{"back", "cpu", ""}, {"back", "smart", "sda"}} {
		if _, err := db.ExecContext(ctx, "INSERT INTO alerts (host_id, kind, target, started_at, message) VALUES (?,?,?,?,?)",
			k.host, k.kind, k.target, start.Add(-time.Hour).Unix(), "x"); err != nil {
			t.Fatal(err)
		}
	}
	a, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	a.started = start
	kinds := func() string {
		o, _, _ := a.List(ctx, 10)
		var ks []string
		for _, v := range o {
			ks = append(ks, v.HostID+":"+v.Kind)
		}
		sort.Strings(ks)
		return strings.Join(ks, ",")
	}

	a.Evaluate(start.Add(5 * time.Second))
	if got := kinds(); got != "back:cpu,back:smart" {
		t.Fatalf("first round after restart: %s", got)
	}
	// back reports, low CPU, but has not re-sent S.M.A.R.T. yet.
	st.mu.Lock()
	st.hosts["back"].lastSeen, st.hosts["back"].last = start.Add(6*time.Second), &proto.Sample{CPU: 5}
	st.mu.Unlock()
	a.Evaluate(start.Add(10 * time.Second))
	if got := kinds(); got != "back:smart" {
		t.Fatalf("after the first report: %s", got)
	}
	// Full state re-sent, disk healthy: resolved.
	ok := true
	st.mu.Lock()
	st.hosts["back"].lastSeen, st.hosts["back"].refreshed = start.Add(11*time.Second), true
	st.hosts["back"].smart = []proto.Smart{{Device: "sda", Healthy: &ok}}
	st.mu.Unlock()
	a.Evaluate(start.Add(12 * time.Second))
	if got := kinds(); got != "" {
		t.Fatalf("after refresh: %s", got)
	}
	// down: offline counts from the start, not from its old last_seen.
	a.Evaluate(start.Add(61 * time.Second))
	if got := kinds(); got != "down:offline" {
		t.Fatalf("offline after OfflineSec since start: %s", got)
	}
}

// After a restart the agent's backlog arrives with the static info but
// without disk usage or S.M.A.R.T. (collected before the server asked for
// them). That must not resolve the open disk and S.M.A.R.T. alerts only for
// the next sample to fire them again; a host that never sends S.M.A.R.T.
// has its alert resolved once refreshGrace has passed.
func TestRefreshedBacklogKeepsAlerts(t *testing.T) {
	ctx := context.Background()
	_, st, db := newTestAlerter(t)
	start := time.Now()
	for _, id := range []string{"h", "nosmart"} {
		// disks as loaded from the DB: stale, below the threshold.
		st.hosts[id] = &hostState{id: id, name: id, lastSeen: start.Add(-5 * time.Second),
			static: &proto.Static{MemTotal: 100}, disks: []proto.DiskUsage{{Mount: "/", Total: 100, Used: 50}}}
	}
	for _, k := range []alertKey{{"h", "smart", "sda"}, {"h", "disk", "/"}, {"nosmart", "smart", "sda"}} {
		if _, err := db.ExecContext(ctx, "INSERT INTO alerts (host_id, kind, target, started_at, message) VALUES (?,?,?,?,?)",
			k.host, k.kind, k.target, start.Add(-time.Hour).Unix(), "x"); err != nil {
			t.Fatal(err)
		}
	}
	a, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	a.started = start
	open := func() string {
		o, _, _ := a.List(ctx, 10)
		var ks []string
		for _, v := range o {
			ks = append(ks, v.HostID+":"+v.Kind)
		}
		sort.Strings(ks)
		return strings.Join(ks, ",")
	}
	ingest := func(id string, at time.Time, static bool, smps ...proto.Sample) {
		p := &proto.Push{Samples: smps}
		if static {
			p.Static = &proto.Static{MemTotal: 100}
		}
		if _, _, _, ok := st.Ingest(id, p, at); !ok {
			t.Fatal("ingest")
		}
	}
	push := func(at time.Time, static bool, smps ...proto.Sample) {
		ingest("h", at, static, slices.Clone(smps)...)
		ingest("nosmart", at, static, slices.Clone(smps)...)
	}
	old := func(d time.Duration) proto.Sample { return proto.Sample{TS: start.Add(d).UnixMilli(), CPU: 1} }

	push(start.Add(2*time.Second), false, old(-time.Minute)) // probe: the server asks for the full state
	a.Evaluate(start.Add(3 * time.Second))
	push(start.Add(3*time.Second), true, old(-55*time.Second), old(-50*time.Second)) // backlog + static
	a.Evaluate(start.Add(4 * time.Second))
	if got := open(); got != "h:disk,h:smart,nosmart:smart" {
		t.Fatalf("after the backlog: %s", got)
	}
	// The forced samples: h's disk is still full and fails S.M.A.R.T.;
	// nosmart has no smartctl.
	bad := false
	full, ok := old(5*time.Second), old(5*time.Second)
	full.Disks = []proto.DiskUsage{{Mount: "/", Total: 100, Used: 95}}
	full.Smart = []proto.Smart{{Device: "sda", Healthy: &bad}}
	ok.Disks = []proto.DiskUsage{{Mount: "/", Total: 100, Used: 50}}
	ingest("h", start.Add(5*time.Second), false, full)
	ingest("nosmart", start.Add(5*time.Second), false, ok)
	a.Evaluate(start.Add(6 * time.Second))
	if got := open(); got != "h:disk,h:smart,nosmart:smart" {
		t.Fatalf("after the fresh sample: %s", got)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM alerts"); n != 3 {
		t.Fatalf("%d alert rows, want 3 (nothing resolved and fired again)", n)
	}
	// No S.M.A.R.T. ever from nosmart: resolved after the grace.
	push(start.Add(refreshGrace+3*time.Second), false, old(refreshGrace+3*time.Second))
	a.Evaluate(start.Add(refreshGrace + 4*time.Second))
	if got := open(); got != "h:disk,h:smart" {
		t.Fatalf("after the grace: %s", got)
	}
}

// Alerts fired in the same round come back in the same order every time.
func TestAlertOrderStable(t *testing.T) {
	a, st, _ := newTestAlerter(t)
	h := &hostState{id: "h", name: "h"}
	st.hosts["h"] = h
	since := time.Unix(1_700_000_000, 0)
	for i, m := range []string{"/var", "/", "/home", "/data", "/srv", "/opt"} {
		a.active[alertKey{"h", "disk", m}] = &activeAlert{id: int64(10 - i), since: since, message: "disk " + m}
	}
	a.active[alertKey{"h", "cpu", ""}] = &activeAlert{id: 20, since: since.Add(-time.Second), message: "cpu"}
	want := "cpu,disk /,disk /data,disk /home,disk /opt,disk /srv,disk /var"
	for range 30 {
		a.publish()
		if got := strings.Join(h.alerts, ","); got != want {
			t.Fatalf("publish order: %s", got)
		}
		o, _, err := a.List(context.Background(), 10)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, v := range o {
			ids = append(ids, fmt.Sprint(v.ID))
		}
		if got := strings.Join(ids, ","); got != "10,9,8,7,6,5,20" {
			t.Fatalf("open order: %s", got)
		}
	}
}

// A sustained condition with one short dip still fires; two dips in a row
// restart the clock.
func TestAlertHoldToleratesDip(t *testing.T) {
	ctx := context.Background()
	a, st, _ := newTestAlerter(t)
	h := &hostState{id: "h", name: "h", static: &proto.Static{MemTotal: 100}, refreshed: true}
	st.hosts["h"] = h
	r := defaultRules()
	r.ForSec = 30
	if err := a.SetRules(ctx, r); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	a.started = t0.Add(-time.Hour)
	run := func(from int, cpus ...float64) {
		for i, c := range cpus {
			at := t0.Add(time.Duration(from+i*5) * time.Second)
			st.mu.Lock()
			h.lastSeen, h.last = at, &proto.Sample{CPU: c}
			st.mu.Unlock()
			a.Evaluate(at)
		}
	}
	firing := func() bool { _, ok := a.active[alertKey{"h", "cpu", ""}]; return ok }

	// Two dips in a row: the clock restarts at 20 s, so nothing by 45 s.
	run(0, 95, 95, 50, 50, 95, 95, 95, 95, 95, 95)
	if firing() {
		t.Fatal("fired although the clock should have restarted")
	}
	run(50, 95) // 30 s since the restart
	if !firing() {
		t.Fatal("did not fire after the restarted hold")
	}
	run(55, 10) // resolve
	if firing() {
		t.Fatal("not resolved")
	}
	// One dip inside the hold: fires on time.
	run(60, 95, 95, 95, 50, 95, 95, 95)
	if !firing() {
		t.Fatal("a single dip restarted the hold")
	}
}

// roundTrip lets a test answer webhook requests without a network.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWebhookRetry(t *testing.T) {
	ctx := context.Background()
	a, _, _ := newTestAlerter(t)
	oldBackoff, oldDrain := webhookBackoff, webhookDrain
	webhookBackoff = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { webhookBackoff, webhookDrain = oldBackoff, oldDrain })

	var mu sync.Mutex
	var codes []int // answers to give, in order (then 200)
	var bodies []string
	a.client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if err := r.Context().Err(); err != nil {
			return nil, err // like a real transport: nothing is sent
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, string(b))
		code := 200
		if len(codes) > 0 {
			code, codes = codes[0], codes[1:]
		}
		return &http.Response{StatusCode: code, Status: fmt.Sprint(code), Body: http.NoBody, Header: http.Header{}}, nil
	})}
	r := defaultRules()
	r.Webhook = "https://discord.com/api/webhooks/1/secret-token"
	if err := a.SetRules(ctx, r); err != nil {
		t.Fatal(err)
	}
	attempts := func(answers []int, text string) int {
		mu.Lock()
		codes, bodies = answers, nil
		mu.Unlock()
		if left := a.deliver(ctx, text); left != "" {
			t.Fatalf("deliver gave back %q", left)
		}
		mu.Lock()
		defer mu.Unlock()
		return len(bodies)
	}
	if n := attempts([]int{429, 503}, "a"); n != 3 {
		t.Fatalf("429, 503, 200: %d attempts", n)
	}
	if !strings.Contains(bodies[2], `"allowed_mentions":{"parse":[]}`) {
		t.Fatalf("discord body: %s", bodies[2])
	}
	// Agent-supplied names cannot ping a Slack channel.
	r.Webhook = "https://hooks.slack.com/services/T/B/x"
	if err := a.SetRules(ctx, r); err != nil {
		t.Fatal(err)
	}
	var slack map[string]string
	if n := attempts(nil, "disk <!channel> full"); n != 1 || json.Unmarshal([]byte(bodies[0]), &slack) != nil || slack["text"] != "disk &lt;!channel&gt; full" {
		t.Fatalf("slack body: %v", bodies)
	}
	if n := attempts([]int{400}, "b"); n != 1 {
		t.Fatalf("400 was retried: %d attempts", n)
	}
	if n := attempts([]int{500, 500, 500, 500, 500}, "c"); n != 4 {
		t.Fatalf("attempts not capped: %d", n)
	}

	// Shutdown: what is still queued is sent before RunNotifier returns.
	mu.Lock()
	bodies = nil
	mu.Unlock()
	a.notify <- "q1"
	a.notify <- "q2"
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	a.RunNotifier(cctx)
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("drained %d of 2 queued messages", len(bodies))
	}
}

func TestWebhookTargets(t *testing.T) {
	for _, bad := range []string{"http://169.254.169.254/latest", "http://[fe80::1]/x", "https://[::ffff:169.254.1.1]/"} {
		r := AlertRules{Webhook: bad}
		if err := r.validate(); !errors.Is(err, errBlockedHook) {
			t.Errorf("%s accepted: %v", bad, err)
		}
	}
	if err := refuseBlockedHook("tcp", "169.254.169.254:80", nil); err == nil {
		t.Error("dial to metadata address allowed")
	}
	if err := refuseBlockedHook("tcp", "192.168.0.10:443", nil); err != nil {
		t.Errorf("LAN webhook refused: %v", err)
	}
	// The API shows a mask; sending it back keeps the stored address.
	hook := "https://hooks.slack.com/services/T000/B000/abcdefgh"
	m := maskWebhook(hook)
	if strings.Contains(m, "T000") || !strings.HasPrefix(m, "https://hooks.slack.com/") {
		t.Fatalf("mask: %s", m)
	}
	if unmaskWebhook(m, hook) != hook || unmaskWebhook("https://x.example/new", hook) != "https://x.example/new" {
		t.Fatal("unmask")
	}
	if r := (AlertRules{Webhook: m}); r.validate() == nil {
		t.Fatal("a stale mask was accepted as an address")
	}
	// Connection failures get one fixed text.
	if got := webhookErrText(&url.Error{Op: "Post", URL: hook, Err: errors.New("dial tcp: connection refused")}); strings.Contains(got, "refused") {
		t.Fatalf("dial detail shown: %s", got)
	}
}
