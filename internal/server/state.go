package server

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"monitoring/internal/proto"
)

const (
	liveInterval = 1  // seconds, while a browser is connected
	idleInterval = 10 // seconds otherwise: one sample per 10 s stored row
	// offlineAfter: a host silent this long is shown offline. Samples are
	// aligned to the interval, so at 10 s one late or failed push is enough;
	// the offline alert waits for its own (longer) OfflineSec.
	offlineAfter = 15 * time.Second
	ringWindow   = 10 * time.Minute // recent live samples kept for chart seeding
	ringMax      = 700              // hard cap per host, whatever the timestamps say
)

// hostState is everything the server keeps in memory about one host.
type hostState struct {
	id         string
	name       string
	secretHash [32]byte
	createdAt  int64
	source     string // "" = agent, "synology" = polled by the server
	sourceErr  string // why a polled host is not reporting
	dockerOn   bool   // containers are collected (Docker added in the dashboard)

	// pendingSecret: key rotation in progress; sent to the agent until it
	// signs with it.
	pendingSecret string
	lastSigTS     int64     // newest signed timestamp seen (replay guard)
	tokens        float64   // push rate limit (token bucket)
	tokAt         time.Time // last refill
	pins          []string  // server pins the agent reported accepting
	// pendingHeld: the pending secret is not yet stored in the DB, so it
	// is not offered to the agent (a failed DB write would lock it out).
	pendingHeld bool

	static   *proto.Static
	disks    []proto.DiskUsage
	smart    []proto.Smart // latest S.M.A.R.T. (agent sends it every ~10 min)
	last     *proto.Sample
	lastSeen time.Time
	ring     []proto.Sample // ordered by TS; readers may range over it under s.mu
	// skewMs: server time minus the agent's clock when its newest push
	// arrived, in milliseconds (positive = agent clock behind). Set by
	// Ingest from the signed request time, which is taken right after the
	// newest sample (sample times in a backlog are minutes old).
	skewMs int64

	pushing    atomic.Int32 // pushes of this host being read or handled
	clockLogAt time.Time    // last log line about samples dropped for their time
	savedSeen  int64        // last_seen as stored in the DB

	alerts []string // open alert messages, set by the Alerter

	// refreshed: the agent has re-sent its static info since this server
	// started; until then each reply asks for it (and for disks and
	// S.M.A.R.T., which follow in the next samples). refreshedAt: when.
	refreshed   bool
	refreshedAt time.Time
	// disksSeen: a sample since the start carried disk usage (until then
	// h.disks is the DB's copy, up to minutes old).
	disksSeen bool

	disksDirty  bool
	staticDirty bool
}

// State is the live view of all hosts. Agents authenticate against it
// without touching the DB on every push.
type State struct {
	mu    sync.RWMutex
	hosts map[string]*hostState

	viewers atomic.Int32 // connected SSE clients
}

func LoadState(ctx context.Context, db *Store) (*State, error) {
	st := &State{hosts: map[string]*hostState{}}
	rows, err := db.QueryContext(ctx, `SELECT h.id, h.name, h.secret_hash, h.static_json, h.disks_json, h.created_at, h.last_seen, h.docker_on, h.pending_secret, n.kind
		FROM hosts h LEFT JOIN nas n ON n.host_id = h.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h hostState
		var secret []byte
		var static, disks sql.NullString
		var lastSeen sql.NullInt64
		var source sql.NullString
		var dockerOn int
		var pending sql.NullString
		if err := rows.Scan(&h.id, &h.name, &secret, &static, &disks, &h.createdAt, &lastSeen, &dockerOn, &pending, &source); err != nil {
			return nil, err
		}
		copy(h.secretHash[:], secret)
		h.source = source.String
		h.dockerOn = dockerOn != 0
		h.pendingSecret = pending.String
		if static.Valid {
			h.static = &proto.Static{}
			_ = json.Unmarshal([]byte(static.String), h.static)
		}
		if disks.Valid {
			_ = json.Unmarshal([]byte(disks.String), &h.disks)
		}
		if lastSeen.Valid {
			h.lastSeen = time.Unix(lastSeen.Int64, 0)
			h.savedSeen = lastSeen.Int64
		}
		st.hosts[h.id] = &h
	}
	return st, rows.Err()
}

type authResult int

const (
	authOK     authResult = iota
	authBad               // unknown host or wrong signature
	authClock             // timestamp outside SignSkew
	authReplay            // timestamp not newer than the last one
	authRate              // too many requests
)

const (
	pushRate  = 2.0 // per second, sustained
	pushBurst = 6.0 // a backlog is sent in up to 4 pieces per tick
)

// agentAuth is the outcome of a signed agent request.
type agentAuth struct {
	res authResult
	// committed: the agent signed with the pending key, which is now the
	// host key; persist it.
	committed []byte
	// sendSecret: the agent still uses the old key; give it this one.
	sendSecret string
}

// AuthAgent checks a signed request: signature, clock, replay, then rate.
func (s *State) AuthAgent(hostID string, ts int64, sig, msg []byte, pins []string, now time.Time) agentAuth {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hosts[hostID]
	if h == nil || h.source != "" {
		hmac.Equal(proto.Sign(make([]byte, 32), msg), sig) // same work either way
		return agentAuth{res: authBad}
	}
	usedPending := false
	if !hmac.Equal(proto.Sign(h.secretHash[:], msg), sig) {
		if h.pendingSecret == "" || !hmac.Equal(proto.Sign(proto.SigningKey(h.pendingSecret), msg), sig) {
			return agentAuth{res: authBad}
		}
		usedPending = true
	}
	// Checked after the signature so the answer reveals nothing to strangers.
	if d := time.Duration(now.UnixMilli()-ts) * time.Millisecond; d > proto.SignSkew || d < -proto.SignSkew {
		return agentAuth{res: authClock}
	}
	if ts <= h.lastSigTS {
		return agentAuth{res: authReplay}
	}
	if h.tokAt.IsZero() {
		h.tokens = pushBurst
	} else {
		h.tokens = min(pushBurst, h.tokens+now.Sub(h.tokAt).Seconds()*pushRate)
	}
	h.tokAt = now
	if h.tokens < 1 {
		return agentAuth{res: authRate}
	}
	h.tokens--
	h.lastSigTS = ts
	h.pins = pins

	out := agentAuth{res: authOK}
	switch {
	case usedPending:
		copy(h.secretHash[:], proto.SigningKey(h.pendingSecret))
		h.pendingSecret = ""
		out.committed = slices.Clone(h.secretHash[:])
	case h.pendingSecret != "" && !h.pendingHeld:
		out.sendSecret = h.pendingSecret
	}
	return out
}

var (
	errNotAgent   = errors.New("에이전트로 등록된 호스트만 비밀키를 바꿀 수 있습니다")
	errKeyPending = errors.New("이미 비밀키 교체를 기다리는 중입니다. 에이전트가 다음 전송 때 새 키로 바꿉니다")
	errNoHost     = errors.New("호스트가 없습니다")
)

func (s *State) setPendingSecret(id, secret string) error {
	if err := s.holdPendingSecret(id, secret); err != nil {
		return err
	}
	s.releasePendingSecret(id, secret)
	return nil
}

// holdPendingSecret reserves a key rotation without offering the new
// secret to the agent yet. Store it in the DB, then releasePendingSecret
// (or clearPendingSecret if that fails): an agent must never receive a
// secret the server could forget.
func (s *State) holdPendingSecret(id, secret string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hosts[id]
	switch {
	case h == nil:
		return errNoHost
	case h.source != "":
		return errNotAgent
	case h.pendingSecret != "":
		return errKeyPending
	}
	h.pendingSecret, h.pendingHeld = secret, true
	return nil
}

// releasePendingSecret offers a held secret to the agent (after the DB
// has it).
func (s *State) releasePendingSecret(id, secret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.hosts[id]; h != nil && h.pendingSecret == secret {
		h.pendingHeld = false
	}
}

func (s *State) clearPendingSecret(id, secret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.hosts[id]; h != nil && h.pendingSecret == secret {
		h.pendingSecret, h.pendingHeld = "", false
	}
}

// agentHosts lists agent hosts for the certificate page.
func (s *State) agentHosts(now time.Time, next *agentCert) []tlsHost {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []tlsHost{}
	for _, h := range s.hosts {
		if h.source != "" {
			continue
		}
		t := tlsHost{ID: h.id, Name: h.name, Online: s.online(h, now)}
		if next != nil {
			t.Ready = slices.Contains(h.pins, next.pin)
		}
		out = append(out, t)
	}
	return out
}

// Known reports whether hostID is an agent host (cheap pre-check before
// reading a push body).
func (s *State) Known(hostID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h := s.hosts[hostID]
	return h != nil && h.source == ""
}

// maxPushInFlight: an agent sends one push at a time; a second allows for
// a request the agent gave up on that the server is still handling.
const maxPushInFlight = 2

// beginPush admits a push before its body is read, at most maxPushInFlight
// per host: anyone who learns a host id could otherwise make the server
// hold many unauthenticated bodies at once. known is false for an id that
// is not an agent host; done is nil when the host is at its limit, and
// must be called when the push is handled.
func (s *State) beginPush(hostID string) (done func(), known bool) {
	s.mu.RLock()
	h := s.hosts[hostID]
	known = h != nil && h.source == ""
	s.mu.RUnlock()
	if !known {
		return nil, false
	}
	if h.pushing.Add(1) > maxPushInFlight {
		h.pushing.Add(-1)
		return nil, true
	}
	return func() { h.pushing.Add(-1) }, true
}

// clockLog reports whether to log, now, that samples of the host were
// dropped for their timestamps: once per 10 minutes per host.
func (s *State) clockLog(hostID string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hosts[hostID]
	if h == nil || now.Sub(h.clockLogAt) < 10*time.Minute {
		return false
	}
	h.clockLogAt = now
	return true
}

func (s *State) Interval() int {
	if s.viewers.Load() > 0 {
		return liveInterval
	}
	return idleInterval
}

// Ingest records a push. It returns whether the server lacks static info.
func (s *State) Ingest(hostID string, p *proto.Push, now time.Time) (needStatic bool, memTotal, swapTotal uint64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hosts[hostID]
	if h == nil {
		return false, 0, 0, false
	}
	if p.Static != nil {
		h.static = p.Static
		h.staticDirty = true
		if !h.refreshed {
			h.refreshed, h.refreshedAt = true, now
		}
	}
	for i := range p.Samples {
		if !h.dockerOn { // Docker not added: drop what an older agent may still send
			p.Samples[i].Containers, p.Samples[i].DockerErr = nil, ""
		}
		smp := p.Samples[i]
		// A re-sent older sample must not replace newer disk or SMART data.
		if h.last == nil || smp.TS >= h.last.TS {
			if smp.Disks != nil {
				h.disks = smp.Disks
				h.disksDirty, h.disksSeen = true, true
			}
			if smp.Smart != nil {
				h.smart = smp.Smart
			}
			h.last = &smp
		}
		// The ring must stay sorted (it is searched by time) and bounded.
		if n := len(h.ring); n == 0 || smp.TS > h.ring[n-1].TS {
			h.ring = append(h.ring, slimSample(&smp, h.ring))
		}
	}
	// Trim to ringMax and the window by re-slicing; append reallocates (and
	// copies the live part) only now and then, so the cost per push stays
	// small instead of a copy of the whole ring every time.
	drop := max(0, len(h.ring)-ringMax)
	cutoff := now.Add(-ringWindow).UnixMilli()
	drop = max(drop, sort.Search(len(h.ring), func(i int) bool { return h.ring[i].TS >= cutoff }))
	if drop > 0 {
		clear(h.ring[:drop]) // the backing array outlives them: let the GC free their containers
		h.ring = h.ring[drop:]
	}
	// The signed request time is the agent's clock as it sent this push
	// (sample times can be minutes old in a backlog).
	if h.lastSigTS > 0 {
		h.skewMs = now.UnixMilli() - h.lastSigTS
	}
	h.lastSeen = now
	if h.static != nil {
		memTotal, swapTotal = h.static.MemTotal, h.static.SwapTotal
	}
	return h.static == nil || !h.refreshed, memTotal, swapTotal, true
}

// slimSample is what the ring keeps of a sample: only what Recent() charts.
// Of the containers it keeps the running ones, without ID and image; a
// name equal to the one at the same place in the previous ring entry shares
// that string instead of keeping its own copy for every second.
func slimSample(smp *proto.Sample, ring []proto.Sample) proto.Sample {
	slim := *smp
	slim.Cores, slim.Load, slim.Temps, slim.Fans, slim.NICs = nil, nil, nil, nil, nil
	slim.Disks, slim.Smart, slim.GPUs, slim.DockerErr = nil, nil, nil, ""
	slim.Containers = nil
	running := 0
	for i := range smp.Containers {
		if smp.Containers[i].State == "running" {
			running++
		}
	}
	if running == 0 {
		return slim
	}
	var prev []proto.Container
	if n := len(ring); n > 0 {
		prev = ring[n-1].Containers
	}
	slim.Containers = make([]proto.Container, 0, running)
	for _, c := range smp.Containers {
		if c.State != "running" {
			continue
		}
		c.ID, c.Image, c.State = "", "", "running"
		if j := len(slim.Containers); j < len(prev) && prev[j].Name == c.Name {
			c.Name = prev[j].Name
		}
		slim.Containers = append(slim.Containers, c)
	}
	return slim
}

// DockerOn reports whether containers are collected for the host.
func (s *State) DockerOn(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h := s.hosts[id]
	return h != nil && h.dockerOn
}

// setDocker turns container collection on or off; off clears the live list.
func (s *State) setDocker(id string, on bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hosts[id]
	if h == nil {
		return false
	}
	h.dockerOn = on
	if !on && h.last != nil {
		last := *h.last
		last.Containers, last.DockerErr = nil, ""
		h.last = &last
		ring := make([]proto.Sample, len(h.ring))
		for i, smp := range h.ring {
			smp.Containers, smp.DockerErr = nil, ""
			ring[i] = smp
		}
		h.ring = ring
	}
	return true
}

func (s *State) names() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m := make(map[string]string, len(s.hosts))
	for id, h := range s.hosts {
		m[id] = h.name
	}
	return m
}

func (s *State) online(h *hostState, now time.Time) bool {
	return !h.lastSeen.IsZero() && now.Sub(h.lastSeen) < offlineAfter
}

func (s *State) add(h *hostState) {
	s.mu.Lock()
	s.hosts[h.id] = h
	s.mu.Unlock()
}

func (s *State) remove(id string) {
	s.mu.Lock()
	delete(s.hosts, id)
	s.mu.Unlock()
}

func (s *State) rename(id, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hosts[id]
	if h == nil {
		return false
	}
	h.name = name
	return true
}

// Persist writes changed static/disk info and last_seen to the hosts table,
// in one transaction, skipping hosts with nothing new (an UPDATE to the
// same values still rewrites the page on SQLite).
func (s *State) Persist(ctx context.Context, db *Store) {
	type upd struct {
		id            string
		static, disks []byte
		lastSeen      int64
	}
	var ups []upd
	s.mu.Lock()
	for _, h := range s.hosts {
		if h.lastSeen.IsZero() {
			continue
		}
		u := upd{id: h.id, lastSeen: h.lastSeen.Unix()}
		if u.lastSeen == h.savedSeen && !h.staticDirty && !h.disksDirty {
			continue
		}
		if h.staticDirty {
			u.static, _ = json.Marshal(h.static)
			h.staticDirty = false
		}
		if h.disksDirty {
			u.disks, _ = json.Marshal(h.disks)
			h.disksDirty = false
		}
		ups = append(ups, u)
	}
	s.mu.Unlock()
	if len(ups) == 0 {
		return
	}
	err := withTx(ctx, db, func(tx *sql.Tx) error {
		for _, u := range ups {
			if _, err := tx.ExecContext(ctx, `UPDATE hosts SET last_seen=?,
				static_json=COALESCE(?, static_json), disks_json=COALESCE(?, disks_json) WHERE id=?`,
				u.lastSeen, nullBytes(u.static), nullBytes(u.disks), u.id); err != nil {
				return err
			}
		}
		return nil
	})
	s.mu.Lock()
	for _, u := range ups {
		h := s.hosts[u.id]
		switch {
		case h == nil:
		case err != nil: // try again next time
			h.staticDirty = h.staticDirty || u.static != nil
			h.disksDirty = h.disksDirty || u.disks != nil
		default:
			h.savedSeen = u.lastSeen
		}
	}
	s.mu.Unlock()
	if err != nil {
		log.Printf("호스트 상태 저장 실패: %v", err)
	}
}

// SnapshotDisks returns current disk usage of online hosts for the hourly
// disk_1h rows.
func (s *State) SnapshotDisks(now time.Time) map[string][]proto.DiskUsage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string][]proto.DiskUsage{}
	for id, h := range s.hosts {
		if len(h.disks) > 0 && s.online(h, now) {
			out[id] = h.disks
		}
	}
	return out
}

func nullBytes(b []byte) any {
	if b == nil {
		return nil
	}
	return string(b)
}
