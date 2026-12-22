package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"monitoring/internal/proto"
)

// Alerts are evaluated on the server every sweep (5 s) against the latest
// sample of each host. A condition must hold for ForSec before it fires
// (CPU, memory, temperature) so short spikes stay quiet; a single round
// below the line does not restart that clock. Disk usage, the state of
// drives and volumes, offline and stopped-container alerts fire at once.
// Each firing and resolution is stored in the alerts table and, if a webhook
// is set, posted to it. When the state of a drive or volume changes while its
// alert is open, the alert gets the new text and is posted again.
//
// An open alert is resolved only on evidence that the problem is gone, not
// because data is missing: a host not heard from since this server started,
// a Docker error, disk usage and S.M.A.R.T. not yet re-sent, or a drive or
// volume in a state that proves nothing (asleep, being repaired) keep alerts
// open.

const settingAlertRules = "alert_rules"

// hysteresis: a percentage/temperature alert resolves only this far below
// its threshold, so a value hovering at the line does not flap.
const hysteresis = 5

// refreshGrace: how long after a restarted server got a host's static info
// again it still waits for that host's disk usage and S.M.A.R.T. (the agent
// sends them within a sample or two). A NAS is waited for until it was read.
const refreshGrace = time.Minute

type AlertRules struct {
	CPU        float64 `json:"cpu"`         // %, 0 = off
	Mem        float64 `json:"mem"`         // %
	Disk       float64 `json:"disk"`        // % of any filesystem
	Temp       float64 `json:"temp"`        // °C
	ForSec     int     `json:"for_sec"`     // CPU/mem/temp must last this long
	OfflineSec int     `json:"offline_sec"` // 0 = off
	Container  bool    `json:"container"`   // a running container stops
	Webhook    string  `json:"webhook"`     // Discord, Slack or any JSON endpoint
}

func defaultRules() AlertRules {
	return AlertRules{CPU: 90, Mem: 90, Disk: 90, Temp: 85, ForSec: 300, OfflineSec: 60, Container: true}
}

func (r *AlertRules) validate() error {
	for _, v := range []float64{r.CPU, r.Mem, r.Disk} {
		if v < 0 || v > 100 {
			return errors.New("사용률 기준은 0~100 사이여야 합니다 (0 = 끄기)")
		}
	}
	if r.Temp < 0 || r.Temp > 150 {
		return errors.New("온도 기준은 0~150 사이여야 합니다 (0 = 끄기)")
	}
	if r.ForSec < 0 || r.ForSec > 86400 || r.OfflineSec < 0 || r.OfflineSec > 86400 {
		return errors.New("시간은 0~86400초 사이여야 합니다")
	}
	if r.OfflineSec > 0 && r.OfflineSec < 20 {
		return errors.New("오프라인 기준은 20초 이상이어야 합니다")
	}
	r.Webhook = strings.TrimSpace(r.Webhook)
	if r.Webhook != "" {
		if strings.Contains(r.Webhook, webhookMask) { // a stale mask from another tab
			return errors.New("웹훅 주소를 다시 입력하세요")
		}
		u, err := url.Parse(r.Webhook)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(r.Webhook) > 1024 {
			return errors.New("웹훅 주소는 http(s)://로 시작해야 합니다")
		}
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && blockedHookAddr(ip) {
			return errBlockedHook
		}
	}
	return nil
}

// webhookMask replaces the secret part of the webhook URL in API answers:
// the address carries its token, and the dashboard is plain HTTP.
const webhookMask = "••••"

// maskWebhook shows only scheme, host and the last few characters. The
// dashboard sends the mask back unchanged to keep the stored address.
func maskWebhook(hook string) string {
	if hook == "" {
		return ""
	}
	u, err := url.Parse(hook)
	if err != nil || u.Host == "" {
		return webhookMask
	}
	tail := ""
	if r := []rune(hook); len(r) > 16 {
		tail = string(r[len(r)-4:])
	}
	return u.Scheme + "://" + u.Host + "/" + webhookMask + tail
}

// unmaskWebhook turns a mask sent back by the dashboard into the stored address.
func unmaskWebhook(sent, stored string) string {
	if sent != "" && stored != "" && strings.TrimSpace(sent) == maskWebhook(stored) {
		return stored
	}
	return sent
}

var errBlockedHook = errors.New("이 웹훅 주소는 쓸 수 없습니다 (링크 로컬·메타데이터 주소)")

// blockedHookAddr: link-local and cloud metadata addresses are never a
// webhook; refusing them keeps the alert sender from reaching
// instance-metadata services. Private LAN addresses stay allowed.
func blockedHookAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip == awsMetadataV6
}

var awsMetadataV6 = netip.MustParseAddr("fd00:ec2::254")

// refuseBlockedHook checks the address actually dialled, after DNS, so a
// host name that resolves to a blocked address is refused too.
func refuseBlockedHook(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || blockedHookAddr(ap.Addr()) {
		return errBlockedHook
	}
	return nil
}

func webhookClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second, Control: refuseBlockedHook}).DialContext
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: tr,
		// A webhook never needs a redirect; following one would replay the
		// POST to wherever the target points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type alertKey struct{ host, kind, target string }

type activeAlert struct {
	id      int64
	since   time.Time
	value   float64
	message string
}

type condition struct {
	value   float64
	message string
	delay   time.Duration // how long it must hold before firing
	// tolerant: one round below the line does not restart the delay
	// (CPU, memory, temperature judged on single samples).
	tolerant bool
}

// pendingAlert is a condition waiting out its delay.
type pendingAlert struct {
	since    time.Time
	rounds   int  // rounds seen since then
	dips     int  // of those, rounds in which the condition did not hold
	dipped   bool // it did not hold in the last round
	tolerant bool
}

// keep reports whether a pending condition that did not hold this round
// keeps its clock: only a single dip, and at most about one round in ten.
func (p *pendingAlert) keep() bool {
	if !p.tolerant || p.dipped || p.dips >= max(1, p.rounds/10) {
		return false
	}
	p.dips++
	p.rounds++
	p.dipped = true
	return true
}

const (
	ctrMinRun   = time.Minute      // containers that ran shorter are one-off jobs
	ctrStopWait = 15 * time.Second // and restarts within this are not alerts
	// ctrGoneWait: an alerted container missing from the list counts as
	// removed only after this long. A restarted agent's first sample has
	// no containers yet (it learns Docker is on from the first reply).
	ctrGoneWait = 30 * time.Second
	// maxOpenPerHost bounds the alerts one host can open (one per disk,
	// volume, S.M.A.R.T. device and container): each costs a DB row and a
	// webhook.
	maxOpenPerHost = 50
)

// unknownSet marks what could not be judged in a round; open alerts there
// are kept rather than resolved. A key with an empty kind covers the whole
// host except its offline alert; an empty target covers one kind.
type unknownSet map[alertKey]bool

func (u unknownSet) has(k alertKey) bool {
	return u[k] || u[alertKey{host: k.host, kind: k.kind}] || (k.kind != "offline" && u[alertKey{host: k.host}])
}

// AlertView is one alert as the API returns it.
type AlertView struct {
	ID        int64    `json:"id"`
	HostID    string   `json:"host_id"`
	Host      string   `json:"host"`
	Kind      string   `json:"kind"`
	Target    string   `json:"target,omitempty"`
	StartedAt int64    `json:"started_at"`
	EndedAt   *int64   `json:"ended_at,omitempty"`
	Value     *float64 `json:"value,omitempty"`
	Message   string   `json:"message"`
}

type Alerter struct {
	db    *Store
	state *State

	mu      sync.Mutex
	rules   AlertRules
	pending map[alertKey]*pendingAlert
	active  map[alertKey]*activeAlert
	running map[string]map[string]time.Time // host -> container -> running since
	ctrGone map[alertKey]time.Time          // alerted container first missing from the list
	capped  map[string]bool                 // host hit maxOpenPerHost (logged once)
	// started: hosts not heard from since then are judged on data from
	// before the restart, so their alerts wait (see collect).
	started time.Time

	notify chan string
	client *http.Client
}

func NewAlerter(ctx context.Context, db *Store, st *State) (*Alerter, error) {
	a := &Alerter{
		db: db, state: st, rules: defaultRules(),
		pending: map[alertKey]*pendingAlert{},
		active:  map[alertKey]*activeAlert{},
		running: map[string]map[string]time.Time{},
		ctrGone: map[alertKey]time.Time{},
		capped:  map[string]bool{},
		started: time.Now(),
		notify:  make(chan string, 100),
		client:  webhookClient(),
	}
	var raw string
	err := db.QueryRowContext(ctx, "SELECT v FROM settings WHERE k=?", settingAlertRules).Scan(&raw)
	if err == nil {
		r := defaultRules()
		if json.Unmarshal([]byte(raw), &r) == nil && r.validate() == nil {
			a.rules = r
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	// Alerts still open from before a restart continue rather than re-fire.
	rows, err := db.QueryContext(ctx, "SELECT id, host_id, kind, target, started_at, value, message FROM alerts WHERE ended_at IS NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k alertKey
		var al activeAlert
		var since int64
		var v sql.NullFloat64
		if err := rows.Scan(&al.id, &k.host, &k.kind, &k.target, &since, &v, &al.message); err != nil {
			return nil, err
		}
		al.since, al.value = time.Unix(since, 0), v.Float64
		a.active[k] = &al
		if k.kind == "container" {
			// It ran before it stopped. Without this the alert would be
			// resolved on the first round (the container was never seen
			// running by this process) and could never fire again.
			if a.running[k.host] == nil {
				a.running[k.host] = map[string]time.Time{}
			}
			a.running[k.host][k.target] = al.since.Add(-ctrMinRun)
		}
	}
	a.publish()
	return a, rows.Err()
}

func (a *Alerter) Rules() AlertRules {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rules
}

func (a *Alerter) SetRules(ctx context.Context, r AlertRules) error {
	if err := r.validate(); err != nil {
		return err
	}
	b, _ := json.Marshal(r)
	if _, err := a.db.ExecContext(ctx, "INSERT INTO settings (k, v) VALUES (?, ?)"+a.db.upsertTail([]string{"v"}), settingAlertRules, string(b)); err != nil {
		return err
	}
	a.mu.Lock()
	a.rules = r
	a.pending = map[alertKey]*pendingAlert{} // thresholds changed: restart the clocks
	a.mu.Unlock()
	return nil
}

// Evaluate checks every host once. Called from the 5 s sweep.
func (a *Alerter) Evaluate(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	// One DB time budget per round: with the DB down, a round of many
	// alerts fails fast and is retried on the next one.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := a.rules
	conds, unknown, hosts := a.collect(r, now)

	open := map[string]int{}
	for k := range a.active {
		open[k.host]++
	}
	for k, c := range conds {
		if al := a.active[k]; al != nil {
			al.value = c.value
			// The state of a drive or volume got worse (a degraded volume
			// crashed) or changed: that is news. The other messages carry
			// numbers that move all the time.
			if (k.kind == "smart" || k.kind == "volume") && c.message != al.message {
				a.reword(ctx, al, c.message, hosts[k.host])
			}
			continue
		}
		if c.delay > 0 {
			p := a.pending[k]
			if p == nil {
				a.pending[k] = &pendingAlert{since: now, rounds: 1, tolerant: c.tolerant}
				continue
			}
			p.rounds++
			p.dipped = false
			if now.Sub(p.since) < c.delay {
				continue
			}
		}
		if k.kind != "offline" && open[k.host] >= maxOpenPerHost {
			if !a.capped[k.host] {
				a.capped[k.host] = true
				log.Printf("알림이 너무 많아 새 알림을 건너뜁니다: %q (열린 알림 %d개)", hosts[k.host], open[k.host])
			}
			continue
		}
		// pending is dropped only once stored, so a failed INSERT is
		// retried on the next round rather than after another delay.
		if a.fire(ctx, k, c, hosts[k.host], now) {
			delete(a.pending, k)
			open[k.host]++
		}
	}
	for k, p := range a.pending {
		if _, ok := conds[k]; ok {
			continue
		}
		if unknown.has(k) || !p.keep() {
			delete(a.pending, k)
		}
	}
	for k, al := range a.active {
		if _, ok := conds[k]; ok {
			continue
		}
		name, exists := hosts[k.host]
		// No data this round (host offline, not yet reported since a
		// restart, Docker error, ...): keep the alert until it is known.
		if exists && unknown.has(k) {
			continue
		}
		a.resolve(ctx, k, al, name, exists, now)
	}
	for h := range a.capped {
		if open[h] < maxOpenPerHost {
			delete(a.capped, h)
		}
	}
	a.publish()
}

// collect returns the conditions that currently hold and what could not be
// judged. Thresholds of alerts already firing are lowered by the hysteresis
// margin.
func (a *Alerter) collect(r AlertRules, now time.Time) (map[alertKey]condition, unknownSet, map[string]string) {
	conds := map[alertKey]condition{}
	unknown := unknownSet{}
	hosts := map[string]string{}
	limit := func(k alertKey, th float64) float64 {
		if a.active[k] != nil {
			return th - hysteresis
		}
		return th
	}
	hold := time.Duration(r.ForSec) * time.Second
	forText := fmtDur(hold)

	a.state.mu.RLock()
	defer a.state.mu.RUnlock()
	for id, h := range a.state.hosts {
		hosts[id] = h.name
		if h.lastSeen.IsZero() {
			unknown[alertKey{host: id}] = true
			continue // never reported
		}
		// lastSeen before the start comes from the DB: everything known
		// about the host predates the restart. Wait for it to report (or
		// to stay silent for OfflineSec) instead of resolving or firing.
		fresh := !h.lastSeen.Before(a.started)
		if !fresh {
			unknown[alertKey{host: id}] = true
			unknown[alertKey{id, "offline", ""}] = true
		}
		if !a.state.online(h, now) {
			unknown[alertKey{host: id}] = true // its last metrics are stale
			// Silence counts from the start at the earliest: this server
			// could not hear anything while it was down.
			silent := now.Sub(h.lastSeen)
			if h.lastSeen.Before(a.started) {
				silent = now.Sub(a.started)
			}
			if r.OfflineSec > 0 && silent >= time.Duration(r.OfflineSec)*time.Second {
				conds[alertKey{id, "offline", ""}] = condition{value: now.Sub(h.lastSeen).Seconds(), message: "에이전트 응답 없음"}
			}
			continue
		}
		smp := h.last
		if !fresh || smp == nil {
			unknown[alertKey{host: id}] = true
			continue
		}
		if k := (alertKey{id, "cpu", ""}); r.CPU > 0 && smp.CPU >= limit(k, r.CPU) {
			conds[k] = condition{value: smp.CPU, message: fmt.Sprintf("CPU 사용률 %.0f%% (기준 %.0f%%, %s 이상)", smp.CPU, r.CPU, forText), delay: hold, tolerant: true}
		}
		if h.static != nil && h.static.MemTotal > 0 {
			p := float64(smp.MemUsed) / float64(h.static.MemTotal) * 100
			if k := (alertKey{id, "mem", ""}); r.Mem > 0 && p >= limit(k, r.Mem) {
				conds[k] = condition{value: p, message: fmt.Sprintf("메모리 사용률 %.0f%% (기준 %.0f%%, %s 이상)", p, r.Mem, forText), delay: hold, tolerant: true}
			}
		} else {
			unknown[alertKey{host: id, kind: "mem"}] = true // total not known yet
		}
		if t := smp.TempCPU; t != nil {
			if k := (alertKey{id, "temp", ""}); r.Temp > 0 && *t >= limit(k, r.Temp) {
				conds[k] = condition{value: *t, message: fmt.Sprintf("CPU 온도 %.0f°C (기준 %.0f°C, %s 이상)", *t, r.Temp, forText), delay: hold, tolerant: true}
			}
		}
		// After a restart the server asks for the host's full state again.
		// Disk usage (the DB's copy may be minutes old) and S.M.A.R.T.
		// (kept in memory only) come with the samples after the static
		// info, which a backlog can precede. Until they arrive, or for
		// refreshGrace after the static info (a host without smartctl
		// never sends S.M.A.R.T.), missing or old data is not "healthy".
		waiting := !h.refreshed || now.Sub(h.refreshedAt) < refreshGrace
		// A NAS's storage is read on its own and may fail for longer.
		if !h.disksSeen && (waiting || h.source != "") {
			unknown[alertKey{host: id, kind: "disk"}] = true
			unknown[alertKey{host: id, kind: "volume"}] = true
		} else {
			listed, lostPool := map[string]bool{}, false
			for _, d := range h.disks {
				listed[d.Mount] = true
				lostPool = lostPool || (d.Problem != "" && strings.HasPrefix(d.Mount, poolName))
				switch k := (alertKey{id, "volume", d.Mount}); {
				case d.Problem != "":
					what := "볼륨 " + d.Mount
					if strings.HasPrefix(d.Mount, poolName) {
						what = d.Mount
					}
					conds[k] = condition{message: fmt.Sprintf("%s 상태 이상: %s", what, d.Problem)}
				case d.Note != "":
					unknown[k] = true // being repaired, say: not healthy again yet
				}
				if d.Total == 0 { // a crashed NAS volume: how full it was is not known any more
					unknown[alertKey{id, "disk", d.Mount}] = true
					continue
				}
				p := float64(d.Used) / float64(d.Total) * 100
				if k := (alertKey{id, "disk", d.Mount}); r.Disk > 0 && p >= limit(k, r.Disk) {
					conds[k] = condition{value: p, message: fmt.Sprintf("디스크 %s 사용률 %.0f%% (기준 %.0f%%)", d.Mount, p, r.Disk)}
				}
			}
			// Volumes that went away with their pool are lost, not repaired.
			for k := range a.active {
				if lostPool && k.host == id && (k.kind == "volume" || k.kind == "disk") && !listed[k.target] {
					unknown[k] = true
				}
			}
		}
		// A NAS always has drives: no list means it could not be read yet.
		if h.smart == nil && (waiting || h.source != "") {
			unknown[alertKey{host: id, kind: "smart"}] = true
		}
		for _, d := range h.smart {
			switch k := (alertKey{id, "smart", d.Device}); {
			case d.Healthy == nil:
				unknown[k] = true // asleep, or a state we do not know: no sign that it got better
			case !*d.Healthy && d.Problem != "":
				conds[k] = condition{message: fmt.Sprintf("디스크 %s (%s) 상태 이상: %s", d.Device, d.Model, d.Problem)}
			case !*d.Healthy:
				conds[k] = condition{message: fmt.Sprintf("디스크 %s (%s) S.M.A.R.T. 검사 실패", d.Device, d.Model)}
			}
		}

		// Containers: alert when one that was seen running is now stopped.
		// One that is removed altogether was taken down on purpose.
		switch {
		case !h.dockerOn:
			// Docker turned off in the dashboard: its alerts resolve.
			delete(a.running, id)
		case smp.DockerErr != "":
			// A Docker error says nothing about the containers.
			unknown[alertKey{host: id, kind: "container"}] = true
		default:
			a.collectContainers(r, id, smp.Containers, now, conds, unknown)
		}
	}
	for id := range a.running {
		if _, ok := hosts[id]; !ok {
			delete(a.running, id)
		}
	}
	for k := range a.ctrGone {
		if a.active[k] == nil {
			delete(a.ctrGone, k)
		}
	}
	return conds, unknown, hosts
}

func (a *Alerter) collectContainers(r AlertRules, id string, ctrs []proto.Container, now time.Time, conds map[alertKey]condition, unknown unknownSet) {
	seen := a.running[id]
	if seen == nil {
		seen = map[string]time.Time{}
		a.running[id] = seen
	}
	present := map[string]bool{}
	for _, c := range ctrs {
		present[c.Name] = true
		k := alertKey{id, "container", c.Name}
		delete(a.ctrGone, k)
		since, wasRunning := seen[c.Name]
		switch {
		case c.State == "running":
			if !wasRunning {
				seen[c.Name] = now
			}
		case wasRunning && now.Sub(since) < ctrMinRun && a.active[k] == nil:
			delete(seen, c.Name) // a short job finished: not an alert
		case wasRunning && r.Container:
			conds[k] = condition{message: fmt.Sprintf("컨테이너 %s 중지됨 (%s)", c.Name, c.State), delay: ctrStopWait}
		}
	}
	for n := range seen {
		if present[n] {
			continue
		}
		k := alertKey{id, "container", n}
		if a.active[k] != nil {
			first, ok := a.ctrGone[k]
			if !ok {
				first = now
				a.ctrGone[k] = now
			}
			if now.Sub(first) < ctrGoneWait {
				unknown[k] = true
				continue
			}
		}
		delete(seen, n)
	}
}

// fire stores and announces a new alert. It reports false if the alert
// could not be stored (retried on the next round).
func (a *Alerter) fire(ctx context.Context, k alertKey, c condition, host string, now time.Time) bool {
	al := &activeAlert{since: now, value: c.value, message: c.message}
	res, err := a.db.ExecContext(ctx, "INSERT INTO alerts (host_id, kind, target, started_at, value, message) VALUES (?,?,?,?,?,?)",
		k.host, k.kind, k.target, now.Unix(), finite(c.value), c.message)
	if err != nil {
		log.Printf("알림 저장 실패: %v", err)
		return false
	}
	al.id, _ = res.LastInsertId()
	a.active[k] = al
	// %q: host names and messages carry agent-supplied text.
	log.Printf("알림 발생: %q: %q", host, c.message)
	a.send(fmt.Sprintf("🔴 [경고] %s: %s", host, c.message))
	return true
}

// reword gives an open alert a new text and announces it. If it cannot be
// stored, the old text stays and the next round tries again.
func (a *Alerter) reword(ctx context.Context, al *activeAlert, message, host string) {
	if _, err := a.db.ExecContext(ctx, "UPDATE alerts SET message=? WHERE id=?", message, al.id); err != nil {
		log.Printf("알림 저장 실패: %v", err)
		return
	}
	al.message = message
	log.Printf("알림 변경: %q: %q", host, message)
	a.send(fmt.Sprintf("🔴 [경고] %s: %s", host, message))
}

func (a *Alerter) resolve(ctx context.Context, k alertKey, al *activeAlert, host string, hostExists bool, now time.Time) {
	if _, err := a.db.ExecContext(ctx, "UPDATE alerts SET ended_at=? WHERE id=?", now.Unix(), al.id); err != nil {
		log.Printf("알림 해소 저장 실패: %v", err)
		return
	}
	delete(a.active, k)
	delete(a.ctrGone, k)
	if hostExists {
		a.send(fmt.Sprintf("✅ [해소] %s: %s (%s 동안)", host, al.message, fmtDur(now.Sub(al.since))))
	}
}

// publish copies the open alerts onto the hosts so the live views show them.
func (a *Alerter) publish() {
	by := map[string][]string{}
	keys := make([]alertKey, 0, len(a.active))
	for k := range a.active {
		keys = append(keys, k)
	}
	// Alerts fired in the same round share since: break ties so the
	// order on the host cards does not change with map iteration.
	sort.Slice(keys, func(i, j int) bool {
		x, y := a.active[keys[i]], a.active[keys[j]]
		if !x.since.Equal(y.since) {
			return x.since.Before(y.since)
		}
		if keys[i].kind != keys[j].kind {
			return keys[i].kind < keys[j].kind
		}
		return keys[i].target < keys[j].target
	})
	for _, k := range keys {
		by[k.host] = append(by[k.host], a.active[k].message)
	}
	a.state.mu.Lock()
	for id, h := range a.state.hosts {
		h.alerts = by[id]
	}
	a.state.mu.Unlock()
}

func (a *Alerter) send(text string) {
	if a.rules.Webhook == "" {
		return
	}
	// Names in the text come from agents: no line breaks or other control
	// characters that could fake extra lines in the chat channel.
	text = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, text)
	select {
	case a.notify <- text:
	default:
		log.Printf("웹훅 대기열이 가득 차 알림을 버렸습니다")
	}
}

// Webhook retries: waits between attempts, a cap on one message's total
// retry time (the queue behind it waits), and the time queued messages
// get at shutdown. Variables so tests can shorten them.
var (
	webhookBackoff  = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}
	webhookMaxRetry = 2 * time.Minute
	webhookDrain    = 5 * time.Second
)

// RunNotifier posts queued messages to the webhook, one at a time, in order.
func (a *Alerter) RunNotifier(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			a.drain("")
			return
		case text := <-a.notify:
			if left := a.deliver(ctx, text); left != "" {
				a.drain(left)
				return
			}
		}
	}
}

// deliver posts one message, retrying transient failures (network errors,
// 429 and 5xx). It returns the message if shutdown interrupted it.
func (a *Alerter) deliver(ctx context.Context, text string) (unsent string) {
	start := time.Now()
	for attempt := 0; ; attempt++ {
		hook := a.Rules().Webhook
		if hook == "" {
			return "" // webhook removed meanwhile
		}
		err := a.post(ctx, hook, text)
		if err == nil {
			return ""
		}
		if ctx.Err() != nil {
			return text
		}
		wait, retry := retryWait(err, attempt)
		if !retry || time.Since(start)+wait > webhookMaxRetry {
			log.Printf("웹훅 전송 실패: %v", redactURLError(err))
			return ""
		}
		select {
		case <-ctx.Done():
			return text
		case <-time.After(wait):
		}
	}
}

// drain gives the messages still queued at shutdown (first, then the
// queue) one attempt each within a short deadline.
func (a *Alerter) drain(first string) {
	ctx, cancel := context.WithTimeout(context.Background(), webhookDrain)
	defer cancel()
	hook := a.Rules().Webhook
	if hook == "" {
		return // removed meanwhile: nothing to send to
	}
	for text := first; ; text = "" {
		if text == "" {
			select {
			case text = <-a.notify:
			default:
				return
			}
		}
		if ctx.Err() != nil {
			log.Printf("웹훅: 종료 중이라 알림 %d개를 보내지 못했습니다", len(a.notify)+1)
			return
		}
		if err := a.post(ctx, hook, text); err != nil {
			log.Printf("웹훅 전송 실패: %v", redactURLError(err))
		}
	}
}

// hookStatusError: the webhook answered with an HTTP error.
type hookStatusError struct {
	code       int
	status     string
	retryAfter time.Duration // from Retry-After, 0 if absent
}

func (e *hookStatusError) Error() string { return "응답 " + e.status }

// retryWait says whether a failed post is worth another attempt, and when.
func retryWait(err error, attempt int) (time.Duration, bool) {
	if attempt >= len(webhookBackoff) {
		return 0, false
	}
	wait := webhookBackoff[attempt]
	var se *hookStatusError
	if errors.As(err, &se) {
		switch {
		case se.code == http.StatusTooManyRequests:
			if se.retryAfter > 0 {
				wait = min(se.retryAfter, time.Minute)
			}
		case se.code >= 500:
		default:
			return 0, false // 3xx/4xx: the same request will fail again
		}
	} else if errors.Is(err, errBlockedHook) {
		return 0, false
	}
	return wait, true
}

func parseRetryAfter(v string) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t)
	}
	return 0
}

// post sends text in the shape the target expects: Discord wants
// "content", Slack and Mattermost "text"; others get both.
func (a *Alerter) post(ctx context.Context, hook, text string) error {
	if hook == "" {
		return errors.New("웹훅 주소가 없습니다")
	}
	var body any
	switch u, _ := url.Parse(hook); {
	case u != nil && strings.Contains(u.Host, "discord"):
		// Host names and messages come from agents: never let them ping
		// @everyone or a role.
		body = map[string]any{"content": text, "allowed_mentions": map[string]any{"parse": []string{}}}
	case u != nil && strings.Contains(u.Host, "slack"):
		// Slack reads <!channel>, <!everyone> and links from <...>.
		body = map[string]string{"text": slackEscaper.Replace(text)}
	default:
		body = map[string]string{"text": text, "content": text}
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return &hookStatusError{code: resp.StatusCode, status: resp.Status, retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	}
	return nil
}

var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// webhookErrText is what the dashboard shows for a failed test post. A
// connection failure gets one fixed text (details go to the log), so the
// test button cannot be used to probe which hosts and ports answer.
func webhookErrText(err error) string {
	var se *hookStatusError
	switch {
	case errors.As(err, &se):
		return se.Error()
	case errors.Is(err, errBlockedHook):
		return errBlockedHook.Error()
	}
	return "웹훅 주소에 연결할 수 없습니다 (자세한 원인은 서버 로그에 있습니다)"
}

// List returns open alerts and the most recent ones (open or closed).
func (a *Alerter) List(ctx context.Context, limit int) (open, recent []AlertView, err error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id, host_id, kind, target, started_at, ended_at, value, message
		FROM alerts ORDER BY started_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	names := a.state.names()
	for rows.Next() {
		var v AlertView
		var ended sql.NullInt64
		var val sql.NullFloat64
		if err := rows.Scan(&v.ID, &v.HostID, &v.Kind, &v.Target, &v.StartedAt, &ended, &val, &v.Message); err != nil {
			return nil, nil, err
		}
		if ended.Valid {
			v.EndedAt = &ended.Int64
		}
		if val.Valid {
			v.Value = &val.Float64
		}
		v.Host = names[v.HostID]
		if v.Host == "" {
			v.Host = "(삭제된 호스트)"
		}
		recent = append(recent, v)
	}
	a.mu.Lock()
	for k, al := range a.active {
		id := al.since.Unix()
		open = append(open, AlertView{ID: al.id, HostID: k.host, Host: names[k.host], Kind: k.kind, Target: k.target,
			StartedAt: id, Value: ptrF(al.value), Message: al.message})
	}
	a.mu.Unlock()
	sort.Slice(open, func(i, j int) bool {
		if open[i].StartedAt != open[j].StartedAt {
			return open[i].StartedAt > open[j].StartedAt
		}
		return open[i].ID > open[j].ID // same second: keep a fixed order
	})
	return open, recent, rows.Err()
}

func finite(v float64) any {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return v
}

func ptrF(v float64) *float64 { return &v }

func fmtDur(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d초", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d분", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d시간 %d분", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d일 %d시간", int(d.Hours())/24, int(d.Hours())%24)
}

// redactURLError drops the URL from an HTTP client error: webhook URLs carry
// their secret token in the path.
func redactURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		host := "?"
		if u, perr := url.Parse(ue.URL); perr == nil {
			host = u.Host
		}
		return fmt.Errorf("%s %s: %w", ue.Op, host, ue.Err)
	}
	return err
}
