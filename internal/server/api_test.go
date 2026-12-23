package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"monitoring/internal/proto"
)

func newTestServer(t *testing.T) (*Server, *State, *Store) {
	t.Helper()
	ctx := context.Background()
	db, err := OpenStore(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "s.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st := &State{hosts: map[string]*hostState{}}
	al, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	return New(Config{SecretKey: "test-secret-key-0123456789"}, db, st, al), st, db
}

func call(h http.HandlerFunc, method, target, body string, pathValues ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for i := 0; i+1 < len(pathValues); i += 2 {
		req.SetPathValue(pathValues[i], pathValues[i+1])
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

type historyOut struct {
	Step   int64      `json:"step"`
	TS     []int64    `json:"ts"`
	CPU    []*float64 `json:"cpu"`
	CPUMax []*float64 `json:"cpu_max"`
	Mem    []*float64 `json:"mem"`
	Temp   []*float64 `json:"temp"`
}

func vals(p []*float64) []any {
	out := make([]any, len(p))
	for i, v := range p {
		if v != nil {
			out[i] = *v
		}
	}
	return out
}

func TestHistoryStep(t *testing.T) {
	for rg, want := range map[string]int64{"1h": 10, "6h": 60, "24h": 60, "7d": 420, "30d": 3600, "1y": 86400} {
		r := historyRanges[rg]
		step := historyStep(r.span, r.step)
		if step != want || int64(r.span/time.Second)/step > historyMaxPoints {
			t.Errorf("%s: step %d, want %d", rg, step, want)
		}
	}
}

// 7d is averaged into 7-minute points; *_max columns keep the maximum.
func TestHistoryDownsample(t *testing.T) {
	ctx := context.Background()
	srv, st, db := newTestServer(t)
	st.hosts["h"] = &hostState{id: "h", name: "h"}
	b := time.Now().Unix() - 7200
	b -= b % 420
	ins := func(ts int64, cpu, cpuMax float64) {
		if _, err := db.ExecContext(ctx, "INSERT INTO host_1m (host_id, ts, cpu, cpu_max) VALUES ('h', ?, ?, ?)", ts, cpu, cpuMax); err != nil {
			t.Fatal(err)
		}
	}
	// The range begins somewhere in its first point, which counts in full.
	first := histStart(time.Now().Add(-7*24*time.Hour).Unix(), 420, time.Local)
	for i := range 7 {
		ins(first+int64(i)*60, float64(i+2), 1)
		ins(b+int64(i)*60, float64(i+1), float64(10*(i+1)))
	}
	ins(b+420, 100, 100)
	rec := call(srv.handleHistory, "GET", "/api/hosts/h/history?range=7d", "", "id", "h")
	var out historyOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if out.Step != 420 || !slices.Equal(out.TS, []int64{first, b, b + 420}) {
		t.Fatalf("buckets: step %d ts %v", out.Step, out.TS)
	}
	if got := vals(out.CPU); got[0] != 5.0 || got[1] != 4.0 || got[2] != 100.0 {
		t.Errorf("cpu averages: %v", got)
	}
	if got := vals(out.CPUMax); got[1] != 70.0 || got[2] != 100.0 {
		t.Errorf("cpu_max maxima: %v", got)
	}
	if out.Temp[0] != nil || len(out.Temp) != 3 {
		t.Errorf("all-null column: %v", vals(out.Temp))
	}
}

// A day begins at local midnight, also where the clocks change.
func TestHistoryDayStart(t *testing.T) {
	zone := func(name string) *time.Location {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Skip(err)
		}
		return loc
	}
	seoul, berlin, santiago := zone("Asia/Seoul"), zone("Europe/Berlin"), zone("America/Santiago")
	for _, c := range []struct {
		loc      *time.Location
		at, want string
	}{
		{seoul, "2026-12-22T00:00:00+09:00", "2026-12-22T00:00:00+09:00"},
		{seoul, "2026-12-22T08:59:00+09:00", "2026-12-22T00:00:00+09:00"}, // still 21 December in UTC
		{seoul, "2026-12-22T23:59:59+09:00", "2026-12-22T00:00:00+09:00"},
		{berlin, "2026-03-29T23:00:00+02:00", "2026-03-29T00:00:00+01:00"}, // 23 hours long
		{berlin, "2026-10-25T23:00:00+01:00", "2026-10-25T00:00:00+02:00"}, // 25 hours long
	} {
		at, _ := time.Parse(time.RFC3339, c.at)
		want, _ := time.Parse(time.RFC3339, c.want)
		if got := histStart(at.Unix(), histDay, c.loc); got != want.Unix() {
			t.Errorf("%s in %s: day starts %s, want %s", c.at, c.loc, time.Unix(got, 0).In(c.loc), c.want)
		}
	}
	// Midnight is skipped on 2026-09-06 in Chile: every hour of that day must
	// still land in one point.
	first := histStart(time.Date(2026, 9, 6, 1, 0, 0, 0, santiago).Unix(), histDay, santiago)
	last := histStart(time.Date(2026, 9, 6, 23, 0, 0, 0, santiago).Unix(), histDay, santiago)
	if first != last {
		t.Errorf("one day in two points: %d and %d", first, last)
	}
	// Shorter steps stay aligned to UTC, like the stored rows.
	if got := histStart(1000, 420, seoul); got != 840 {
		t.Errorf("7-minute point starts at %d, want 840", got)
	}
}

// 1y gives one average a day.
func TestHistoryYear(t *testing.T) {
	ctx := context.Background()
	srv, st, db := newTestServer(t)
	st.hosts["h"] = &hostState{id: "h", name: "h"}
	now := time.Now()
	day := func(back int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day()-back, 0, 0, 0, 0, time.Local)
	}
	// The range begins in the middle of a day, and that day counts in full.
	first := time.Unix(histStart(now.Add(-365*24*time.Hour).Unix(), histDay, time.Local), 0)
	for from, cpu := range map[time.Time]float64{first: 10, day(10): 20, day(9): 40, day(3): 60} { // nothing on days 8 to 4
		for hour := 1; hour <= 20; hour++ { // also inside a day of 23 hours, or one without a midnight
			v := cpu + float64(hour%2)*10 // the average is cpu + 5
			if _, err := db.ExecContext(ctx, "INSERT INTO host_1h (host_id, ts, cpu, cpu_max) VALUES ('h', ?, ?, ?)",
				from.Add(time.Duration(hour)*time.Hour).Unix(), v, v+1); err != nil {
				t.Fatal(err)
			}
		}
	}
	rec := call(srv.handleHistory, "GET", "/api/hosts/h/history?range=1y", "", "id", "h")
	var out historyOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if want := []int64{first.Unix(), day(10).Unix(), day(9).Unix(), day(3).Unix()}; out.Step != 86400 || !slices.Equal(out.TS, want) {
		t.Fatalf("step %d ts %v, want %v", out.Step, out.TS, want)
	}
	if got := vals(out.CPU); got[0] != 15.0 || got[1] != 25.0 || got[2] != 45.0 || got[3] != 65.0 {
		t.Errorf("cpu averages: %v", got)
	}
	if got := vals(out.CPUMax); got[0] != 21.0 || got[1] != 31.0 || got[3] != 71.0 {
		t.Errorf("cpu_max maxima: %v", got)
	}
}

// For 1h the points newer than the last stored row come from memory.
func TestHistoryRingTail(t *testing.T) {
	ctx := context.Background()
	srv, st, db := newTestServer(t)
	now := time.Now().Unix()
	base := now - now%10 - 60
	for i, cpu := range []float64{10, 20} {
		if _, err := db.ExecContext(ctx, "INSERT INTO host_10s (host_id, ts, cpu, cpu_max) VALUES ('h', ?, ?, ?)", base+int64(i)*10, cpu, cpu+1); err != nil {
			t.Fatal(err)
		}
	}
	h := &hostState{id: "h", name: "h", static: &proto.Static{MemTotal: 200}}
	h.ring = append(h.ring, proto.Sample{TS: base*1000 + 500, CPU: 99}) // already stored
	for i := range 20 {
		h.ring = append(h.ring, proto.Sample{TS: (base+20+int64(i))*1000 + 200, CPU: float64(i), MemUsed: 50})
	}
	st.hosts["h"] = h
	rec := call(srv.handleHistory, "GET", "/api/hosts/h/history?range=1h", "", "id", "h")
	var out historyOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	want := []int64{base, base + 10, base + 20, base + 30}
	if len(out.TS) != 4 || out.TS[0] != want[0] || out.TS[3] != want[3] {
		t.Fatalf("ts %v, want %v", out.TS, want)
	}
	if got := vals(out.CPU); got[0] != 10.0 || got[1] != 20.0 || got[2] != 4.5 || got[3] != 14.5 {
		t.Errorf("cpu: %v", got)
	}
	if got := vals(out.CPUMax); got[2] != 9.0 || got[3] != 19.0 {
		t.Errorf("cpu_max: %v", got)
	}
	if got := vals(out.Mem); got[2] != 25.0 {
		t.Errorf("mem %%: %v", got)
	}
}

func TestRecentLite(t *testing.T) {
	srv, st, _ := newTestServer(t)
	h := &hostState{id: "h", name: "h"}
	for i := range 200 {
		h.ring = append(h.ring, proto.Sample{TS: int64(i) * 1000, CPU: float64(i), MemUsed: uint64(i),
			Containers: []proto.Container{{Name: "web", State: "running", CPU: 1}, {Name: "db", State: "running", CPU: 2, Partial: i == 199}}})
	}
	st.hosts["h"] = h
	rec := call(srv.handleRecent, "GET", "/api/hosts/h/recent?lite=1", "", "id", "h")
	var lite map[string][]float64
	if err := json.Unmarshal(rec.Body.Bytes(), &lite); err != nil {
		t.Fatal(err)
	}
	if len(lite) != 3 || len(lite["ts"]) != litePoints || lite["cpu"][0] != 80 || lite["mem"][litePoints-1] != 199 {
		t.Fatalf("lite: keys %d, %d points", len(lite), len(lite["ts"]))
	}

	rec = call(srv.handleRecent, "GET", "/api/hosts/h/recent?container=db", "", "id", "h")
	var full recentSeries
	if err := json.Unmarshal(rec.Body.Bytes(), &full); err != nil {
		t.Fatal(err)
	}
	db := full.Containers["db"]
	if len(full.Containers) != 1 || db == nil || len(full.TS) != 200 {
		t.Fatalf("container filter: %v", full.Containers)
	}
	if db.CPU[198] == nil || db.CPU[199] != nil {
		t.Fatal("partial reading not sent as null")
	}
	if rec := call(srv.handleRecent, "GET", "/api/hosts/x/recent?lite=1", "", "id", "x"); rec.Code != 404 {
		t.Fatalf("unknown host: %d", rec.Code)
	}
}

func TestWriteJSONGzip(t *testing.T) {
	big := map[string]string{"x": strings.Repeat("monitoring ", 500)}
	get := func(accept string, v any) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/hosts", nil)
		if accept != "" {
			req.Header.Set("Accept-Encoding", accept)
		}
		rec := httptest.NewRecorder()
		writeJSONGz(rec, req, 200, v)
		return rec
	}
	for i := range 3 { // the pooled writer is reused cleanly
		v := map[string]string{"x": big["x"] + strings.Repeat("!", i)}
		rec := get("gzip, deflate, br", v)
		if rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatal("large answer not compressed")
		}
		zr, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(zr)
		var back map[string]string
		if json.Unmarshal(raw, &back) != nil || back["x"] != v["x"] {
			t.Fatalf("compressed body %d does not decode", i)
		}
	}
	if rec := get("", big); rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("compressed without Accept-Encoding")
	}
	if rec := get("gzip", map[string]int{"n": 1}); rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("tiny answer compressed")
	}
	if rec := get("gzip;q=0", big); rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("gzip;q=0 ignored")
	}
}

// Once an account exists, setup answers 409 without running argon2id.
func TestSetupConflictWithoutHashing(t *testing.T) {
	srv, _, _ := newTestServer(t)
	if rec := call(srv.handleSetup, "POST", "/api/auth/setup", `{"username":"admin","password":"long-password-1"}`); rec.Code != 200 {
		t.Fatalf("first setup: %d %s", rec.Code, rec.Body)
	}
	// Hold every hash slot: a setup that hashed before checking would block.
	for range cap(hashSlots) {
		hashSlots <- struct{}{}
	}
	defer func() {
		for range cap(hashSlots) {
			<-hashSlots
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req := httptest.NewRequest("POST", "/api/auth/setup", strings.NewReader(`{"username":"evil","password":"long-password-2"}`)).WithContext(ctx)
	rec := httptest.NewRecorder()
	start := time.Now()
	srv.handleSetup(rec, req)
	if rec.Code != http.StatusConflict || time.Since(start) > time.Second {
		t.Fatalf("second setup: %d after %v: %s", rec.Code, time.Since(start), rec.Body)
	}
}

// The webhook URL is masked in answers; the mask sent back keeps it.
func TestAlertRulesMaskWebhook(t *testing.T) {
	srv, _, _ := newTestServer(t)
	hook := "https://discord.com/api/webhooks/123/very-secret-token"
	body, _ := json.Marshal(map[string]any{"cpu": 90, "mem": 90, "disk": 90, "temp": 85, "for_sec": 300, "offline_sec": 60, "webhook": hook})
	rec := call(srv.handlePutRules, "PUT", "/api/alert-rules", string(body))
	var got AlertRules
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "secret") || got.Webhook == "" {
		t.Fatalf("webhook not masked: %s", rec.Body)
	}
	// The dashboard saves other settings with the mask unchanged.
	body, _ = json.Marshal(map[string]any{"cpu": 80, "mem": 90, "disk": 90, "temp": 85, "for_sec": 300, "offline_sec": 60, "webhook": got.Webhook})
	if rec := call(srv.handlePutRules, "PUT", "/api/alert-rules", string(body)); rec.Code != 200 {
		t.Fatalf("save with mask: %d %s", rec.Code, rec.Body)
	}
	if r := srv.alerts.Rules(); r.Webhook != hook || r.CPU != 80 {
		t.Fatalf("stored rules: %+v", r)
	}
	// A failed test post shows no connection detail.
	rec = call(srv.handleTestWebhook, "POST", "/api/alert-rules/test", `{"webhook":"http://127.0.0.1:1/hook"}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "웹훅 주소에 연결할 수 없습니다") {
		t.Fatalf("test post: %d %s", rec.Code, rec.Body)
	}
}

func TestHandleSetupValidation(t *testing.T) {
	srv, _, _ := newTestServer(t)
	rec := call(srv.handleSetup, "POST", "/api/auth/setup", `{"username":"admin","password":"short"}`)
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("비밀번호는")) {
		t.Fatalf("short password: %d %s", rec.Code, rec.Body)
	}
}
