package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"monitoring/internal/proto"
)

// nasSample builds a sample from a storage answer in DSM's own format.
func nasSample(t *testing.T, storage string) proto.Sample {
	t.Helper()
	p := &nasPoll{slowFresh: true, storageOK: true}
	if err := json.Unmarshal([]byte(storage), &p.storage); err != nil {
		t.Fatal(err)
	}
	return p.buildSample(&dsmUtil{}, time.Now())
}

// A drive has two verdicts: its place in the pool and its health. Either one
// can be bad while the other says "normal", and unused drives, hot spares
// and caches are not "normal" but fine.
func TestNASDriveStates(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		name                    string
		status, overview, smart string
		healthy                 *bool
		problem, note           string
	}{
		{"fine", "normal", "normal", "normal", &yes, "", ""},
		{"DSM 5 words", "normal", "", "safe", &yes, "", ""},
		{"S.M.A.R.T. only", "", "", "normal", &yes, "", ""},
		{"status only", "normal", "", "", &yes, "", ""},
		{"nothing sent", "", "", "", nil, "", ""},
		{"no S.M.A.R.T., but DSM is content", "normal", "normal", "unknown", &yes, "", ""},
		{"health cannot be read", "normal", "unknown", "unknown", nil, "", "상태를 알 수 없음"},
		{"no overall verdict", "normal", "unknown", "normal", nil, "", "상태를 알 수 없음"},
		{"DSM 5 while a test runs", "normal", "", "90%", nil, "", "S.M.A.R.T. 테스트 중"},
		{"a warning is no failure", "normal", "warning", "normal", nil, "", "경고"},
		{"the slot was switched off", "normal", "disabled", "", &no, "드라이브 슬롯이 꺼짐", ""},
		{"a task of a drive", "background_x", "normal", "normal", nil, "", "작업 중"},
		{"DSM knows nothing", "unknown", "", "", nil, "", "상태를 알 수 없음"},
		{"not on the compatibility list", "normal", "unverified", "normal", &yes, "", ""},
		{"hot spare or cache", "not_use", "normal", "normal", &yes, "", ""},
		{"initialized, unused", "sys_partition_normal", "normal", "normal", &yes, "", ""},
		{"dropped from its pool, healthy itself", "crashed", "normal", "normal", &no, "고장", ""},
		{"system partition", "system_crashed", "normal", "normal", &no, "시스템 파티션 실패", ""},
		{"in the pool, failing", "normal", "", "failing", &no, "", ""}, // "S.M.A.R.T. 검사 실패"
		{"overall verdict only", "normal", "critical", "normal", &no, "위험", ""},
		{"the worse of two", "system_crashed", "failing", "normal", &no, "고장 임박", ""},
		{"S.M.A.R.T. is worse than the rest", "system_crashed", "", "failing", &no, "", ""},
		{"case and spaces", " Crashed ", "", "normal", &no, "고장", ""},
		{"deactivated", "deactivated", "normal", "normal", nil, "", "비활성화됨"},
		{"a word we do not know", "polishing", "normal", "normal", nil, "", "polishing"},
		{"unknown, but clearly bad", "partition_failed", "normal", "normal", &no, "partition_failed", ""},
		{"unknown S.M.A.R.T. word", "normal", "normal", "polishing", nil, "", "polishing"},
		{"S.M.A.R.T. damage", "normal", "normal", "damage", &no, "", ""},
	} {
		s := nasSample(t, fmt.Sprintf(`{"disks":[{"id":"sata1","name":"Drive 1","status":%q,"overview_status":%q,"smart_status":%q}]}`, c.status, c.overview, c.smart))
		d := s.Smart[0]
		if (d.Healthy == nil) != (c.healthy == nil) || (d.Healthy != nil && *d.Healthy != *c.healthy) || d.Problem != c.problem || d.Note != c.note {
			h := "nil"
			if d.Healthy != nil {
				h = fmt.Sprint(*d.Healthy)
			}
			t.Errorf("%s: healthy %s problem %q note %q", c.name, h, d.Problem, d.Note)
		}
	}
}

func spacesOf(s proto.Sample) string {
	var got []string
	for _, d := range s.Disks {
		got = append(got, d.Mount+"="+d.Problem+"/"+d.Note)
	}
	return strings.Join(got, ",")
}

func TestNASVolumeStates(t *testing.T) {
	vol := func(id, pool, status, summary, total string) string {
		return fmt.Sprintf(`{"id":%q,"vol_path":"/%s","pool_path":%q,"status":%q,"summary_status":%q,"size":{"total":%q,"used":"10"}}`, id, id, pool, status, summary, total)
	}
	pool := func(id, status, summary string, raids ...int) string {
		var r []string
		for _, n := range raids {
			r = append(r, fmt.Sprintf(`{"raidStatus":%d}`, n))
		}
		return fmt.Sprintf(`{"id":%q,"num_id":1,"status":%q,"summary_status":%q,"raids":[%s]}`, id, status, summary, strings.Join(r, ","))
	}
	for _, c := range []struct {
		name, volumes, pools string
		want                 string // mount=problem/note, ...
	}{
		{"fine", vol("v1", "p1", "normal", "normal", "100"), pool("p1", "normal", "normal", 1, 1), "/v1=/"},
		{"no pools listed (DSM 5)", vol("v1", "", "normal", "", "100"), "", "/v1=/"},
		{"degraded", vol("v1", "p1", "degrade", "degrade", "100"), pool("p1", "degrade", "degrade", 2), "/v1=성능 저하 (드라이브 이상)/"},
		{"degraded on the pool alone", vol("v1", "p1", "normal", "normal", "100"), pool("p1", "degrade", "degrade"), "/v1=성능 저하 (드라이브 이상)/"},
		{"degraded, hidden by a running task", vol("v1", "p1", "background_scrubbing", "background_scrubbing", "100"), pool("p1", "background_scrubbing", "background", 1, 2), "/v1=성능 저하 (드라이브 이상)/"},
		{"one array degraded, one crashed", vol("v1", "p1", "normal", "", "100"), pool("p1", "background", "", 2, 4), "/v1=손상됨/"},
		{"the summary is worse", vol("v1", "p1", "normal", "read_only", "100"), "", "/v1=읽기 전용/"},
		{"no size and nothing to say", vol("v1", "p1", "normal", "", "0"), "", ""},
		{"no size yet", vol("v1", "p1", "creating", "", "0"), "", "/v1=/만드는 중"},
		{"degraded on a crashed pool", vol("v1", "p1", "degrade", "", "100"), pool("p1", "crashed", ""), "/v1=손상됨/"},
		{"a pool without a volume, being repaired", "", pool("p1", "repairing", "", 1), "스토리지 풀 1=/복구 중"},
		{"needs attention", vol("v1", "p1", "attention", "attention", "100"), pool("p1", "attention", "attention", 1), "/v1=/주의"},
		{"scrubbing", vol("v1", "p1", "background_scrubbing", "normal", "100"), "", "/v1=/데이터 스크러빙 중"},
		{"a task we do not know", vol("v1", "p1", "background_polishing", "", "100"), "", "/v1=/작업 중"},
		{"rebuilding", vol("v1", "p1", "normal", "normal", "100"), pool("p1", "repairing", "", 1), "/v1=/복구 중"},
		{"a word we do not know", vol("v1", "p1", "polishing", "", "100"), "", "/v1=/polishing"},
		{"drives not on the compatibility list", vol("v1", "p1", "has_unverified_disk", "", "100"), pool("p1", "has_unverified_disk", "", 1), "/v1=/"},
		{"an empty pool that is fine", vol("v1", "p1", "normal", "", "100"), pool("p1", "normal", "") + "," + pool("p2", "normal", ""), "/v1=/"},
	} {
		if got := spacesOf(nasSample(t, `{"volumes":[`+c.volumes+`],"storagePools":[`+c.pools+`]}`)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The shape of a real answer: a DS920+ with one array that lost a drive and
// two that lost more. The drives left are all "normal", the lost ones are
// not listed, and the crashed volume has no path, size or file system.
func TestNASDegradedArray(t *testing.T) {
	s := nasSample(t, `{
		"disks": [
			{"id":"sata1","name":"Drive 1","status":"normal","smart_status":"normal","used_by":"reuse_2"},
			{"id":"sata2","name":"Drive 2","status":"normal","smart_status":"normal","used_by":"reuse_1"}],
		"storagePools": [
			{"id":"reuse_1","status":"degrade","summary_status":"degrade","raids":[{"designedDiskCount":3,"normalDevCount":2,"raidStatus":2,"devices":[{"id":"sata2","slot":1,"status":"normal"}]}],"size":{"used":"7000","total":"8000"}},
			{"id":"reuse_2","status":"crashed","summary_status":"crashed","raids":[{"raidStatus":2}],"size":{"used":"0","total":"0"}},
			{"id":"reuse_3","status":"crashed","summary_status":"crashed","raids":[{"raidStatus":2}],"pool_child":[],"size":{}}],
		"missing_pools": [{"id":"pool_7","num_id":7},{"id":"reuse_1"}],
		"volumes": [
			{"id":"volume_1","status":"degrade","summary_status":"degrade","fs_type":"ext4","vol_path":"/volume1","pool_path":"reuse_1","size":{"total":"8000","used":"6000"}},
			{"id":"volume_2","status":"crashed","summary_status":"crashed","fs_type":null,"pool_path":"reuse_2","readonly":null,"size":{"free_inode":"0","total":"0","total_device":"8000","used":"0"}}]}`)
	want := "/volume1=성능 저하 (드라이브 이상)/,/volume2=손상됨/,스토리지 풀 3=손상됨/,스토리지 풀 7=드라이브를 찾을 수 없음/"
	if got := spacesOf(s); got != want {
		t.Errorf("%q, want %q", got, want)
	}
	for _, d := range s.Smart {
		if d.Healthy == nil || !*d.Healthy {
			t.Errorf("%s: not healthy", d.Device)
		}
	}
}

// From a healthy DS1618+ that is nearly full: DSM calls volume and pool
// "attention". That is the business of the disk usage alert.
func TestNASNearlyFull(t *testing.T) {
	s := nasSample(t, `{
		"disks": [{"id":"sata5","name":"Drive 5","status":"not_use","smart_status":"normal","overview_status":"normal","used_by":"hotspare","disabled":null}],
		"storagePools": [{"id":"reuse_1","num_id":1,"status":"attention","summary_status":"attention","raids":[{"raidStatus":1}],"space_status":{"detail":"fs_almost_full","status":"pool_normal","summary_status":"attention"}}],
		"missing_pools": [],
		"volumes": [{"id":"volume_1","num_id":1,"status":"attention","summary_status":"attention","vol_path":"/volume1","pool_path":"reuse_1","fs_type":"btrfs","space_status":{"detail":"fs_almost_full","status":"fs_almost_full","summary_status":"attention"},"size":{"total":"100","used":"97"}}]}`)
	if got := spacesOf(s); got != "/volume1=/" {
		t.Errorf("volume: %q", got)
	}
	// The same word, for a reason that is a failure, and for one we do not know.
	for why, want := range map[string]string{"fs_fs_error": "/volume1=파일 시스템 오류/", "fs_polished": "/volume1=/주의"} {
		s := nasSample(t, `{"volumes": [{"id":"volume_1","status":"attention","summary_status":"attention","vol_path":"/volume1","space_status":{"status":"`+why+`"},"size":{"total":"100","used":"10"}}]}`)
		if got := spacesOf(s); got != want {
			t.Errorf("%s: %q, want %q", why, got, want)
		}
	}
	if d := s.Smart[0]; d.Healthy == nil || !*d.Healthy || d.Note != "" {
		t.Errorf("hot spare: %+v", d)
	}
}

// Fields we only read for the states must not cost us the rest when some
// DSM version sends them in another shape.
func TestNASOddShapes(t *testing.T) {
	s := nasSample(t, `{
		"disks": [{"id":"sata1","name":"Drive 1","status":"normal","smart_status":"normal","overview_status":{"a":1},"drive_status_key":7}],
		"storagePools": {"pool_1":"normal"}, "missing_pools": [3, null, {"id":["x"]}],
		"volumes": [{"id":"volume_1","status":"normal","summary_status":null,"space_status":"fs_normal","pool_path":5,"vol_path":"/volume1","size":{"total":"100","used":"50"}}]}`)
	if len(s.Smart) != 1 || s.Smart[0].Healthy == nil || !*s.Smart[0].Healthy || len(s.Disks) != 1 || s.Disks[0].Used != 50 || spacesOf(s) != "/volume1=/" {
		t.Errorf("lost data or made some up: %+v %+v", s.Disks, s.Smart)
	}
}

// Every label reaches the screen through i18n.js: both other languages need it.
func TestNASLabelsTranslated(t *testing.T) {
	b, err := webFS.ReadFile("web/assets/i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, states := range []map[string]dsmState{dsmDriveStates, dsmSpaceStates} {
		for word, st := range states {
			if st.label != "" && strings.Count(string(b), "'"+st.label+"': '") < 2 {
				t.Errorf("%s: %q is not translated to English and Japanese", word, st.label)
			}
		}
	}
	if strings.Count(string(b), "'작업 중': '") < 2 { // any other background task
		t.Error("작업 중 is not translated")
	}
}

// nasAlerts runs an alerter over one NAS host. step feeds the next state (nil
// lists: storage could not be read) and returns the open alerts and what was
// announced since the last step.
func nasAlerts(t *testing.T) (step func(at time.Duration, disks []proto.DiskUsage, smart []proto.Smart) (open, sent string), start time.Time) {
	ctx := context.Background()
	_, st, db := newTestAlerter(t)
	start = time.Now()
	st.hosts["n"] = &hostState{id: "n", name: "nas", source: "synology"}
	a, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	a.started = start.Add(-time.Second)
	r := defaultRules()
	r.Webhook = "http://127.0.0.1:1/hook" // never sent: no notifier runs
	if err := a.SetRules(ctx, r); err != nil {
		t.Fatal(err)
	}
	return func(at time.Duration, disks []proto.DiskUsage, smart []proto.Smart) (string, string) {
		t.Helper()
		now := start.Add(at)
		p := &proto.Push{Samples: []proto.Sample{{TS: now.UnixMilli(), Disks: disks, Smart: smart}}}
		if at == 0 {
			p.Static = &proto.Static{MemTotal: 100}
		}
		if _, _, _, ok := st.Ingest("n", p, now); !ok {
			t.Fatal("ingest")
		}
		a.Evaluate(now)
		list, _, err := a.List(ctx, 20)
		if err != nil {
			t.Fatal(err)
		}
		var open, sent []string
		for _, x := range list {
			open = append(open, x.Kind+" "+x.Message)
		}
		for {
			select {
			case m := <-a.notify:
				sent = append(sent, fmt.Sprint(m))
				continue
			default:
			}
			break
		}
		return strings.Join(open, " | "), strings.Join(sent, " | ")
	}, start
}

func TestNASStateAlerts(t *testing.T) {
	step, _ := nasAlerts(t)
	vol := func(problem, note string) []proto.DiskUsage {
		return []proto.DiskUsage{{Mount: "/volume1", Device: "volume_1", Total: 100, Used: 10, Problem: problem, Note: note}}
	}
	yes, no := true, false
	drive := func(healthy *bool, problem, note string) []proto.Smart {
		return []proto.Smart{{Device: "Drive 3", Model: "WDC X", Healthy: healthy, Problem: problem, Note: note}}
	}
	check := func(at time.Duration, d []proto.DiskUsage, s []proto.Smart, wantOpen, wantSent string) {
		t.Helper()
		open, sent := step(at, d, s)
		if open != wantOpen {
			t.Errorf("%v: open %q, want %q", at, open, wantOpen)
		}
		if (wantSent == "") != (sent == "") || !strings.Contains(sent, wantSent) {
			t.Errorf("%v: sent %q, want %q", at, sent, wantSent)
		}
	}
	// Maintenance and unknown words are no reason to wake anybody.
	check(0, vol("", "데이터 스크러빙 중"), drive(nil, "", "polishing"), "", "")
	check(time.Minute, vol("", ""), drive(&yes, "", ""), "", "")
	// A drive drops out and the volume is degraded.
	check(2*time.Minute, vol("성능 저하", ""), drive(&yes, "", ""), "volume 볼륨 /volume1 상태 이상: 성능 저하", "볼륨 /volume1 상태 이상: 성능 저하")
	check(3*time.Minute, vol("성능 저하", ""), drive(&yes, "", ""), "volume 볼륨 /volume1 상태 이상: 성능 저하", "") // said once
	// It gets worse: that is news, and still one alert.
	check(4*time.Minute, vol("손상됨", ""), drive(&yes, "", ""), "volume 볼륨 /volume1 상태 이상: 손상됨", "볼륨 /volume1 상태 이상: 손상됨")
	// Being repaired is not repaired.
	check(5*time.Minute, vol("", "복구 중"), drive(&yes, "", ""), "volume 볼륨 /volume1 상태 이상: 손상됨", "")
	check(6*time.Minute, vol("", ""), drive(&yes, "", ""), "", "해소")
	// The drive itself; then a state that proves nothing; then replaced.
	check(7*time.Minute, vol("", ""), drive(&no, "고장", ""), "smart 디스크 Drive 3 (WDC X) 상태 이상: 고장", "상태 이상: 고장")
	check(8*time.Minute, vol("", ""), drive(nil, "", "비활성화됨"), "smart 디스크 Drive 3 (WDC X) 상태 이상: 고장", "")
	check(9*time.Minute, vol("", ""), drive(&yes, "", ""), "", "해소")
	check(10*time.Minute, vol("", ""), drive(&no, "", ""), "smart 디스크 Drive 3 (WDC X) S.M.A.R.T. 검사 실패", "S.M.A.R.T. 검사 실패")
	check(11*time.Minute, vol("", ""), drive(&yes, "", ""), "", "해소")
	// Nearly full, then crashed (no size any more): the usage was not solved.
	full := []proto.DiskUsage{{Mount: "/volume1", Device: "volume_1", Total: 100, Used: 95}}
	check(12*time.Minute, full, nil, "disk 디스크 /volume1 사용률 95% (기준 90%)", "사용률 95%")
	lost := "disk 디스크 /volume1 사용률 95% (기준 90%)"
	open, sent := step(13*time.Minute, []proto.DiskUsage{{Mount: "/volume1", Device: "volume_1", Problem: "손상됨"}}, nil)
	if !strings.Contains(open, lost) || !strings.Contains(open, "손상됨") || strings.Contains(sent, "해소") {
		t.Errorf("crashed: open %q sent %q", open, sent)
	}
	// The whole pool goes away and takes the volume off the list.
	open, sent = step(14*time.Minute, []proto.DiskUsage{{Mount: poolName + "1", Device: "pool_1", Problem: "드라이브를 찾을 수 없음"}}, nil)
	if strings.Count(open, "|") != 2 || strings.Contains(sent, "해소") {
		t.Errorf("pool gone: open %q sent %q", open, sent)
	}
	check(15*time.Minute, vol("", ""), nil, "", "해소")
}

// A new text is announced only once it is stored, and stored for good: a
// restarted server must not announce it again.
func TestAlertRewordStored(t *testing.T) {
	ctx := context.Background()
	_, st, db := newTestAlerter(t)
	now := time.Now()
	h := &hostState{id: "n", name: "nas", source: "synology", static: &proto.Static{MemTotal: 100}, refreshed: true}
	st.hosts["n"] = h
	round := func(a *Alerter, problem string) (sent []string) {
		now = now.Add(5 * time.Second)
		st.Ingest("n", &proto.Push{Samples: []proto.Sample{{TS: now.UnixMilli(), Disks: []proto.DiskUsage{{Mount: "/volume1", Total: 100, Problem: problem}}}}}, now)
		a.Evaluate(now)
		for len(a.notify) > 0 {
			sent = append(sent, <-a.notify)
		}
		return sent
	}
	alerter := func() *Alerter {
		a, err := NewAlerter(ctx, db, st)
		if err != nil {
			t.Fatal(err)
		}
		a.started = now.Add(-time.Hour)
		r := defaultRules()
		r.Webhook = "http://127.0.0.1:1/hook"
		if err := a.SetRules(ctx, r); err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := alerter()
	if got := round(a, "성능 저하"); len(got) != 1 {
		t.Fatalf("fired: %q", got)
	}
	if _, err := db.Exec("CREATE TRIGGER no_update BEFORE UPDATE ON alerts BEGIN SELECT RAISE(ABORT, 'down'); END"); err != nil {
		t.Fatal(err)
	}
	if got := round(a, "손상됨"); len(got) != 0 {
		t.Errorf("announced without being stored: %q", got)
	}
	if _, err := db.Exec("DROP TRIGGER no_update"); err != nil {
		t.Fatal(err)
	}
	if got := round(a, "손상됨"); len(got) != 1 {
		t.Errorf("after the DB is back: %q", got)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM alerts WHERE ended_at IS NULL AND message LIKE '%손상됨'"); n != 1 {
		t.Errorf("%d rows with the new text", n)
	}
	if got := round(alerter(), "손상됨"); len(got) != 0 {
		t.Errorf("announced again after a restart: %q", got)
	}
}

// After a restart a NAS whose storage cannot be read yet keeps its drive and
// volume alerts, however long that takes: DSM being busy is no good news.
func TestNASAlertsSurviveRestartUnread(t *testing.T) {
	ctx := context.Background()
	_, st, db := newTestAlerter(t)
	start := time.Now()
	st.hosts["n"] = &hostState{id: "n", name: "nas", source: "synology", lastSeen: start.Add(-5 * time.Second), static: &proto.Static{MemTotal: 100},
		disks: []proto.DiskUsage{{Mount: "/volume1", Total: 100, Used: 10}}} // the DB's copy is older than the alerts
	for _, k := range []alertKey{{"n", "smart", "Drive 3"}, {"n", "volume", "/volume1"}, {"n", "disk", "/volume1"}} {
		if _, err := db.ExecContext(ctx, "INSERT INTO alerts (host_id, kind, target, started_at, message) VALUES (?,?,?,?,?)", k.host, k.kind, k.target, start.Add(-time.Hour).Unix(), "볼륨 /volume1 상태 이상: 성능 저하"); err != nil {
			t.Fatal(err)
		}
	}
	a, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	a.started = start
	for i, at := range []time.Duration{2 * time.Second, refreshGrace, 10 * refreshGrace} {
		now := start.Add(at)
		p := &proto.Push{Samples: []proto.Sample{{TS: now.UnixMilli()}}}
		if i == 0 {
			p.Static = &proto.Static{MemTotal: 100}
		}
		st.Ingest("n", p, now)
		a.Evaluate(now)
		if n := count(t, db, "SELECT COUNT(*) FROM alerts WHERE ended_at IS NULL"); n != 3 {
			t.Fatalf("after %v: %d open alerts, want 3", at, n)
		}
	}
}

// DSM that is busy can answer "success" without a single drive. Taken at its
// word that would resolve every drive and volume alert of the NAS.
func TestNASEmptyStorageAnswer(t *testing.T) {
	storage := `{"disks":[{"id":"sata1","name":"Drive 1","status":"crashed","smart_status":"normal"}],"volumes":[]}`
	dsm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		data := `{}`
		switch r.PostForm.Get("api") {
		case "SYNO.API.Auth":
			data = `{"sid":"x"}`
		case "SYNO.Storage.CGI.Storage":
			data = storage
		}
		fmt.Fprintf(w, `{"success":true,"data":%s}`, data)
	}))
	defer dsm.Close()
	p := &nasPoll{c: &dsmClient{base: dsm.URL, user: "u", pass: "p", http: dsm.Client()}}
	now := time.Now()
	for i, answer := range []string{storage, `{"disks":[],"volumes":[]}`, `null`} {
		storage = answer
		at := now.Add(time.Duration(i) * 2 * nasSlowEvery)
		if err := p.poll(context.Background(), at); err != nil {
			t.Fatal(err)
		}
		if s := p.sample; len(s.Smart) != 1 || s.Smart[0].Problem != "고장" {
			t.Errorf("answer %d: %+v", i, s.Smart)
		}
	}
}

// A crashed volume without a size has no usage to record.
func TestDiskHistorySkipsSizeless(t *testing.T) {
	a, st, db := newTestAlerter(t)
	now := time.Now()
	st.hosts["n"] = &hostState{id: "n", name: "nas", source: "synology", static: &proto.Static{MemTotal: 100}}
	st.Ingest("n", &proto.Push{Samples: []proto.Sample{{TS: now.UnixMilli(), Disks: []proto.DiskUsage{
		{Mount: "/volume1", Total: 100, Used: 50}, {Mount: "/volume2", Problem: "손상됨"}}}}}, now)
	New(Config{SecretKey: "test-secret-key-0123456789"}, db, st, a).writeDisks(context.Background(), now)
	if n := count(t, db, "SELECT COUNT(*) FROM disk_1h"); n != 1 {
		t.Errorf("%d rows, want 1", n)
	}
}
