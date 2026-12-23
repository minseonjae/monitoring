package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeDSM imitates the DSM Web API calls the poller makes.
type fakeDSM struct {
	mu        sync.Mutex
	calls     int
	logins    int
	expireOne atomic.Bool // next utilization call reports an expired session
	sid       string
	leaked    bool // password seen in a URL
}

func (f *fakeDSM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if strings.Contains(r.URL.RawQuery, "passwd") {
		f.leaked = true
	}
	_ = r.ParseForm()
	ok := func(data any) { json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data}) }
	fail := func(code int) {
		json.NewEncoder(w).Encode(map[string]any{"success": false, "error": map[string]int{"code": code}})
	}
	api, method := r.PostForm.Get("api"), r.PostForm.Get("method")
	if api == "SYNO.API.Auth" {
		if method == "logout" {
			ok(nil)
			return
		}
		if r.PostForm.Get("account") != "monitor" || r.PostForm.Get("passwd") != "nas-pass-123" {
			fail(400)
			return
		}
		f.logins++
		f.sid = fmt.Sprintf("sid-%d", f.logins)
		ok(map[string]string{"sid": f.sid})
		return
	}
	if r.PostForm.Get("_sid") != f.sid {
		fail(119)
		return
	}
	switch api {
	case "SYNO.DSM.Info":
		ok(map[string]any{"model": "DS920+", "version_string": "7.2.1-69057 Update 5", "uptime": 86400, "ram": 4096})
	case "SYNO.Core.Network":
		ok(map[string]any{"server_name": "nas"})
	case "SYNO.Core.System":
		ok(map[string]any{"sys_temp": 41, "cpu_vendor": "INTEL", "cpu_family": "Celeron", "cpu_series": "J4125", "cpu_cores": "4"})
	case "SYNO.Storage.CGI.Storage":
		ok(map[string]any{
			"volumes": []any{map[string]any{"id": "volume_1", "vol_path": "/volume1", "fs_type": "btrfs", "status": "normal",
				"size": map[string]string{"total": "1000000000000", "used": "250000000000"}}},
			"disks": []any{
				map[string]any{"id": "sata1", "name": "Drive\x1b 1", "vendor": "WDC", "model": "WD40EFRX", "diskType": "SATA", "status": "normal", "smart_status": "normal", "temp": 35},
				map[string]any{"id": "sata2", "name": "Drive 2", "vendor": "WDC", "model": "WD40EFRX", "diskType": "SATA", "status": "crashed", "temp": 38},
			}})
	case "SYNO.Core.System.Utilization":
		if f.expireOne.CompareAndSwap(true, false) {
			fail(119)
			return
		}
		ok(map[string]any{
			"cpu":     map[string]any{"user_load": 12, "system_load": "5", "other_load": 1},
			"memory":  map[string]any{"memory_size": 4194304, "real_usage": 25, "cached": 1048576, "total_swap": 2097152, "avail_swap": 2097152},
			"network": []any{map[string]any{"device": "total", "rx": 1000, "tx": 2000}, map[string]any{"device": "eth0", "rx": 1000, "tx": 2000}},
			"disk":    map[string]any{"total": map[string]any{"read_byte": 4096, "write_byte": 8192}},
		})
	default:
		fail(102)
	}
}

func TestSynology(t *testing.T) {
	ctx := context.Background()
	db, err := OpenStore(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "n.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dsm := &fakeDSM{}
	ts := httptest.NewTLSServer(dsm)
	defer ts.Close()

	st := &State{hosts: map[string]*hostState{}}
	al, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(Config{SecretKey: "test-secret-key-0123456789"}, db, st, al)

	add := func(body map[string]string) (*httptest.ResponseRecorder, map[string]string) {
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		srv.handleAddNAS(rec, httptest.NewRequest("POST", "/api/nas", bytes.NewReader(b)))
		var out map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}
	req := map[string]string{"url": ts.URL, "username": "monitor", "password": "nas-pass-123"}

	// Self-signed: must be confirmed first.
	rec, out := add(req)
	if rec.Code != http.StatusConflict || len(out["fingerprint"]) != 64 {
		t.Fatalf("want 409 with fingerprint, got %d %v", rec.Code, out)
	}
	fp := out["fingerprint"]
	// Not the one accepted before (the NAS has a new one): the same question,
	// with the new fingerprint. Until then nothing is sent to the NAS.
	req["pin"] = strings.Repeat("0", 64)
	if rec, out := add(req); rec.Code != http.StatusConflict || out["fingerprint"] != fp {
		t.Fatalf("wrong pin: %d %v", rec.Code, out)
	}
	dsm.mu.Lock()
	calls := dsm.calls
	dsm.mu.Unlock()
	if calls != 0 {
		t.Fatalf("%d requests before the certificate was accepted", calls)
	}
	req["pin"], req["password"] = fp, "wrong"
	if rec, out := add(req); rec.Code != http.StatusBadGateway || !strings.Contains(out["error"], "비밀번호") {
		t.Fatalf("wrong password: %d %v", rec.Code, out)
	}
	req["password"] = "nas-pass-123"
	rec, out = add(req)
	if rec.Code != http.StatusOK || out["name"] != "nas" {
		t.Fatalf("add failed: %d %s", rec.Code, rec.Body.String())
	}
	id := out["id"]
	defer srv.nas.stop(id)

	// Stored encrypted.
	var sealed []byte
	if err := db.QueryRow("SELECT secret_enc FROM nas WHERE host_id=?", id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("nas-pass-123")) {
		t.Fatal("password stored in clear")
	}
	if p, err := openSecret("test-secret-key-0123456789", id, sealed); err != nil || p != "nas-pass-123" {
		t.Fatalf("cannot decrypt: %v", err)
	}
	if _, err := openSecret("another-key-0123456789", id, sealed); err == nil {
		t.Fatal("decrypted with the wrong key")
	}

	// Session expiry mid-way: the poller logs in again.
	dsm.expireOne.Store(true)
	deadline := time.Now().Add(15 * time.Second)
	var d *hostDetail
	for time.Now().Before(deadline) {
		d, _ = st.Detail(id, time.Now())
		if d != nil && d.Online && d.Sample != nil && len(d.Smart) == 2 && d.Static != nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if d == nil || !d.Online || d.Sample == nil {
		t.Fatalf("no data from NAS: %+v", d)
	}
	s := d.Sample
	if s.CPU != 18 || s.MemUsed != 1<<30 || s.NetRx != 1000 || s.DiskWrite != 8192 || s.TempCPU == nil || *s.TempCPU != 41 {
		t.Errorf("sample mapping: cpu=%v mem=%v net=%v w=%v temp=%v", s.CPU, s.MemUsed, s.NetRx, s.DiskWrite, s.TempCPU)
	}
	if d.Source != "synology" || d.Static.OSVersion != "DSM 7.2.1-69057 Update 5" || d.Static.MemTotal != 4<<30 || d.Static.CPUCores != 4 {
		t.Errorf("static: source=%q %+v", d.Source, d.Static)
	}
	if len(d.Disks) != 1 || d.Disks[0].Mount != "/volume1" || d.Disks[0].Used != 250000000000 {
		t.Errorf("volumes: %+v", d.Disks)
	}
	if h := d.Smart; len(h) != 2 || !*h[0].Healthy || *h[1].Healthy || h[1].Problem != "고장" {
		t.Errorf("disk health: %+v", h)
	} else if h[0].Device != "Drive 1" { // control characters are dropped, as in agent samples
		t.Errorf("drive name: %q", h[0].Device)
	}
	dsm.mu.Lock()
	logins, leaked := dsm.logins, dsm.leaked
	dsm.mu.Unlock()
	if leaked {
		t.Error("password sent in a URL")
	}
	if logins < 3 { // add-check, poller, re-login after expiry
		t.Errorf("expected a re-login after session expiry, logins=%d", logins)
	}

	// The failed disk raises an alert.
	al.Evaluate(time.Now())
	if open, _, _ := al.List(ctx, 10); len(open) != 1 || open[0].Kind != "smart" {
		t.Errorf("want one S.M.A.R.T. alert, got %+v", open)
	}
}

// TestManualFakeDSM serves the fake DSM on :15001 for manual UI checks.
// MON_FAKE_DSM=1 go test ./internal/server -run TestManualFakeDSM
func TestManualFakeDSM(t *testing.T) {
	if testing.Short() || !manualDSM {
		t.Skip("manual")
	}
	ts := httptest.NewUnstartedServer(&fakeDSM{})
	l, err := net.Listen("tcp", "127.0.0.1:15001")
	if err != nil {
		t.Fatal(err)
	}
	ts.Listener = l
	ts.StartTLS()
	defer ts.Close()
	time.Sleep(5 * time.Minute)
}

var manualDSM = os.Getenv("MON_FAKE_DSM") == "1"

// Boot time is taken from when the uptime was read, so slow polls between
// two info refreshes do not move it (and do not resend static info).
func TestNASBootTimeStable(t *testing.T) {
	p := &nasPoll{}
	t0 := time.Unix(1_800_000_000, 0)
	p.info.Uptime, p.infoAt = 86400, t0
	p.rebuildStatic(t0)
	boot, hash := p.static.BootTime, p.static.Hash
	if boot != t0.Unix()-86400 {
		t.Fatalf("boot time %d", boot)
	}
	p.staticChanged = false
	for i := 1; i <= 3; i++ { // slow polls, info not refreshed
		p.rebuildStatic(t0.Add(time.Duration(i) * time.Minute))
	}
	// Info refreshed 10 min later; the uptime was read a second late.
	p.info.Uptime, p.infoAt = 86400+601, t0.Add(10*time.Minute)
	p.rebuildStatic(t0.Add(10 * time.Minute))
	if p.static.BootTime != boot || p.static.Hash != hash || p.staticChanged {
		t.Fatalf("boot time moved: %d -> %d (changed=%v)", boot, p.static.BootTime, p.staticChanged)
	}
	// A reboot is a real change.
	p.info.Uptime, p.infoAt = 30, t0.Add(20*time.Minute)
	p.rebuildStatic(t0.Add(20 * time.Minute))
	if p.static.BootTime != t0.Add(20*time.Minute).Unix()-30 || !p.staticChanged {
		t.Fatalf("reboot not seen: %d", p.static.BootTime)
	}
}

// A slow poll whose storage read failed sends no disk or S.M.A.R.T. list:
// empty ones would resolve the NAS's open disk alerts without evidence.
func TestNASStorageUnreadSendsNothing(t *testing.T) {
	p := &nasPoll{slowFresh: true}
	if s := p.buildSample(&dsmUtil{}, time.Now()); s.Disks != nil || s.Smart != nil {
		t.Fatalf("storage never read, sent disks %v smart %v", s.Disks, s.Smart)
	}
	p.storageOK = true
	if s := p.buildSample(&dsmUtil{}, time.Now()); s.Disks == nil || s.Smart == nil {
		t.Fatal("storage read: lists missing")
	}
}

// Errors shown in the dashboard: the pin message without the HTTP client's
// prefix (so it can be translated), and no connection detail from the form.
func TestNASErrorTexts(t *testing.T) {
	pin := &errPinChanged{fingerprint: "ab12"}
	wrapped := &url.Error{Op: "Post", URL: "https://nas:5001/webapi/auth.cgi", Err: pin}
	if got := nasErrText(wrapped); got != pin.Error() {
		t.Fatalf("pin error: %q", got)
	}
	if got := nasErrText(&url.Error{Op: "Post", URL: "https://nas:5001/x", Err: errors.New("dial tcp: connection refused")}); got != "NAS에 연결할 수 없습니다: dial tcp: connection refused" {
		t.Fatalf("dial error: %q", got)
	}

	srv, _, _ := newTestServer(t)
	rec := call(srv.handleAddNAS, "POST", "/api/nas", `{"url":"https://127.0.0.1:1","username":"u","password":"p"}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), errNASUnreachable) {
		t.Fatalf("unreachable NAS: %d %s", rec.Code, rec.Body)
	}
}
