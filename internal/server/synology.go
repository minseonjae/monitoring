package server

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"monitoring/internal/proto"
)

// Synology NAS boxes are monitored from the server through the DSM Web API
// (no agent on the NAS). Each NAS is an ordinary host: its samples go
// through the same ingest path as agent pushes, so charts, retention and
// alerts work unchanged; the state of drives and volumes is judged here.
//
// Safety, compared with the old implementation:
//   - TLS is never "verify=False". A certificate that does not chain to a
//     trusted CA must be pinned: its SHA-256 is shown once and accepted by
//     the user, and from then on only that exact certificate is accepted.
//   - The password is stored encrypted (AES-256-GCM, key from
//     MON_SECRET_KEY, bound to the host id) and sent in a POST body, never in
//     a URL. The login session is reused instead of logging in every poll.

const (
	nasFastEvery = 10 * time.Second // utilisation, idle (= idleInterval)
	nasLiveEvery = time.Second      // while someone watches the dashboard
	nasSlowEvery = 60 * time.Second // volumes, disks, temperature
	nasInfoEvery = 10 * time.Minute // model, DSM version, hostname
)

// ---------------------------------------------------------------- secrets --

func secretAEAD(key string) (cipher.AEAD, error) {
	if key == "" {
		return nil, errors.New("서버에 MON_SECRET_KEY가 설정되지 않아 NAS 비밀번호를 저장할 수 없습니다")
	}
	k := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealSecret(key, hostID, plain string) ([]byte, error) {
	aead, err := secretAEAD(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, []byte(plain), []byte(hostID)), nil
}

func openSecret(key, hostID string, sealed []byte) (string, error) {
	aead, err := secretAEAD(key)
	if err != nil {
		return "", err
	}
	if len(sealed) < aead.NonceSize() {
		return "", errors.New("저장된 비밀번호가 손상됐습니다")
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(hostID))
	if err != nil {
		return "", errors.New("저장된 비밀번호를 풀 수 없습니다 (MON_SECRET_KEY가 바뀌었다면 연결 정보를 다시 입력하세요)")
	}
	return string(plain), nil
}

// -------------------------------------------------------------------- TLS --

// errUntrusted carries the fingerprint of a certificate that needs pinning.
type errUntrusted struct{ fingerprint string }

func (e *errUntrusted) Error() string {
	return "NAS 인증서를 신뢰할 수 없습니다 (자체 서명). 지문을 확인하고 신뢰해 주세요: " + e.fingerprint
}

// errPinChanged: the NAS now presents another certificate than the pinned one.
type errPinChanged struct{ fingerprint string }

func (e *errPinChanged) Error() string {
	return fmt.Sprintf("NAS 인증서가 바뀌었습니다 (지문 %s). 의도한 변경이면 연결 정보를 다시 저장하세요", e.fingerprint)
}

// nasConnError: the NAS could not be reached (dial or TLS handshake).
type nasConnError struct{ err error }

func (e *nasConnError) Error() string { return "NAS에 연결할 수 없습니다: " + e.err.Error() }
func (e *nasConnError) Unwrap() error { return e.err }

// errNASUnreachable is what the NAS form shows for any connection failure:
// one fixed text, so the form cannot be used to probe which hosts and ports
// of the server's network answer. The detail goes to the server log.
const errNASUnreachable = "NAS에 연결할 수 없습니다. 주소와 포트를 확인하세요 (자세한 원인은 서버 로그에 있습니다)"

// nasErrText is the message stored for a polling error. The HTTP client
// wraps errors as `Post "https://…": …`; without that prefix the dashboard
// can match (and translate) the Korean messages.
func nasErrText(err error) string {
	var pc *errPinChanged
	if errors.As(err, &pc) {
		return pc.Error()
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return "NAS에 연결할 수 없습니다: " + ue.Err.Error()
	}
	return err.Error()
}

func certFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// nasHTTPClient verifies normally when pin is empty; otherwise it accepts
// only the certificate whose SHA-256 equals pin.
func nasHTTPClient(pin string) *http.Client {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if pin != "" {
		tlsCfg.InsecureSkipVerify = true // replaced by the exact pin check below
		tlsCfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("인증서 없음")
			}
			got := certFingerprint(cs.PeerCertificates[0].Raw)
			if subtle.ConstantTimeCompare([]byte(got), []byte(pin)) != 1 {
				return &errPinChanged{fingerprint: got}
			}
			return nil
		}
	}
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:     tlsCfg,
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     90 * time.Second,
		},
		// DSM never needs redirects for the API; following one could leak
		// the session to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// probeTLS reports whether the NAS certificate is trusted by the system
// roots and, either way, its fingerprint.
func probeTLS(ctx context.Context, rawURL string) (trusted bool, fingerprint string, err error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false, "", err
	}
	if u.Scheme != "https" {
		return true, "", nil
	}
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), "443")
	}
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false, "", &nasConnError{err}
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return false, "", errors.New("NAS가 인증서를 보내지 않았습니다")
	}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	_, verr := certs[0].Verify(x509.VerifyOptions{DNSName: u.Hostname(), Intermediates: inter})
	return verr == nil, certFingerprint(certs[0].Raw), nil
}

// ---------------------------------------------------------------- DSM API --

type dsmClient struct {
	base       string // https://nas.lan:5001
	user, pass string
	http       *http.Client
	sid        string
}

type dsmError struct{ code int }

func (e *dsmError) Error() string {
	switch e.code {
	case 400:
		return "DSM 로그인 실패: 아이디 또는 비밀번호가 틀렸습니다"
	case 401:
		return "DSM 로그인 실패: 비활성화된 계정입니다"
	case 402:
		return "DSM 로그인 실패: 이 계정은 권한이 없습니다"
	case 403, 404, 406:
		return "DSM 로그인 실패: 2단계 인증이 켜진 계정은 쓸 수 없습니다. 모니터링 전용 계정을 만들어 주세요"
	case 407:
		return "DSM 로그인 실패: 이 서버의 IP가 NAS에서 차단됐습니다 (자동 차단 목록 확인)"
	case 105:
		return "DSM 권한 부족: 시스템 정보를 읽으려면 administrators 그룹 계정이 필요합니다"
	}
	return fmt.Sprintf("DSM 오류 %d", e.code)
}

// session errors: the sid expired or was revoked; log in again.
func (e *dsmError) sessionLost() bool { return e.code == 106 || e.code == 107 || e.code == 119 }

func (c *dsmClient) do(ctx context.Context, cgi string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/webapi/"+cgi, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("DSM 응답 %s", resp.Status)
	}
	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&env); err != nil {
		return fmt.Errorf("DSM 응답을 해석할 수 없습니다: %w", err)
	}
	if !env.Success {
		return &dsmError{code: env.Error.Code}
	}
	if out != nil && len(env.Data) > 0 {
		return json.Unmarshal(env.Data, out)
	}
	return nil
}

func (c *dsmClient) login(ctx context.Context) error {
	var data struct {
		SID string `json:"sid"`
	}
	err := c.do(ctx, "auth.cgi", url.Values{
		"api": {"SYNO.API.Auth"}, "version": {"6"}, "method": {"login"},
		"account": {c.user}, "passwd": {c.pass}, "session": {"monitoring"}, "format": {"sid"},
	}, &data)
	if err != nil {
		return err
	}
	if data.SID == "" {
		return errors.New("DSM이 세션을 주지 않았습니다")
	}
	c.sid = data.SID
	return nil
}

func (c *dsmClient) logout() {
	if c.sid == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = c.do(ctx, "auth.cgi", url.Values{"api": {"SYNO.API.Auth"}, "version": {"6"}, "method": {"logout"},
		"session": {"monitoring"}, "_sid": {c.sid}}, nil)
	c.sid = ""
}

// call runs an entry.cgi API, logging in first or again as needed.
func (c *dsmClient) call(ctx context.Context, api, version, method string, out any) error {
	for attempt := 0; attempt < 2; attempt++ {
		if c.sid == "" {
			if err := c.login(ctx); err != nil {
				return err
			}
		}
		err := c.do(ctx, "entry.cgi", url.Values{"api": {api}, "version": {version}, "method": {method}, "_sid": {c.sid}}, out)
		var de *dsmError
		if errors.As(err, &de) && de.sessionLost() {
			c.sid = ""
			continue
		}
		return err
	}
	return errors.New("DSM 세션을 유지할 수 없습니다")
}

// DSM returns numbers sometimes as strings ("123"); jnum accepts both.
type jnum float64

func (n *jnum) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil // unknown format: leave zero rather than fail the poll
	}
	*n = jnum(v)
	return nil
}

// jstr is a string field we can do without: anything but a string is empty
// instead of failing the whole answer.
type jstr string

func (s *jstr) UnmarshalJSON(b []byte) error {
	var v string
	_ = json.Unmarshal(b, &v)
	*s = jstr(v)
	return nil
}

// jlist is a list we can do without: elements of another shape are skipped,
// and anything but a list is empty.
type jlist[T any] []T

func (l *jlist[T]) UnmarshalJSON(b []byte) error {
	var raw []json.RawMessage
	_ = json.Unmarshal(b, &raw)
	*l = nil
	for _, r := range raw {
		var v T
		if json.Unmarshal(r, &v) == nil {
			*l = append(*l, v)
		}
	}
	return nil
}

// jopt is an object we can do without.
type jopt[T any] struct{ v T }

func (o *jopt[T]) UnmarshalJSON(b []byte) error {
	_ = json.Unmarshal(b, &o.v)
	return nil
}

type dsmUtil struct {
	CPU struct {
		User   jnum `json:"user_load"`
		System jnum `json:"system_load"`
		Other  jnum `json:"other_load"`
	} `json:"cpu"`
	Memory struct {
		Size      jnum `json:"memory_size"` // KB
		TotalReal jnum `json:"total_real"`
		AvailReal jnum `json:"avail_real"`
		Buffer    jnum `json:"buffer"`
		Cached    jnum `json:"cached"`
		RealUsage jnum `json:"real_usage"` // %, excludes cache (what DSM shows)
		TotalSwap jnum `json:"total_swap"`
		AvailSwap jnum `json:"avail_swap"`
	} `json:"memory"`
	Network []struct {
		Device string `json:"device"`
		RX     jnum   `json:"rx"` // bytes/s
		TX     jnum   `json:"tx"`
	} `json:"network"`
	Disk struct {
		Total struct {
			Read  jnum `json:"read_byte"` // bytes/s
			Write jnum `json:"write_byte"`
		} `json:"total"`
	} `json:"disk"`
}

type dsmInfo struct {
	Model   string `json:"model"`
	Version string `json:"version_string"`
	Uptime  jnum   `json:"uptime"`
	RAM     jnum   `json:"ram"` // MB
}

type dsmSystem struct {
	SysTemp   jnum   `json:"sys_temp"`
	CPUVendor string `json:"cpu_vendor"`
	CPUFamily string `json:"cpu_family"`
	CPUSeries string `json:"cpu_series"`
	CPUCores  jnum   `json:"cpu_cores"`
	UpTime    string `json:"up_time"` // "2695:44:34"
}

type dsmStorage struct {
	Volumes []struct {
		ID       string `json:"id"`
		VolPath  string `json:"vol_path"`
		PoolPath jstr   `json:"pool_path"` // the pool's id
		FSType   string `json:"fs_type"`
		Status   string `json:"status"`
		Summary  jstr   `json:"summary_status"` // DSM 7
		Space    jopt[struct {
			Status jstr `json:"status"` // the reason, e.g. "fs_almost_full"
		}] `json:"space_status"`
		Size struct {
			Total jnum `json:"total"`
			Used  jnum `json:"used"`
		} `json:"size"`
	} `json:"volumes"`
	Disks []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Vendor      string `json:"vendor"`
		Model       string `json:"model"`
		DiskType    string `json:"diskType"`
		Status      string `json:"status"`           // its place in the pool
		Overview    jstr   `json:"overview_status"`  // its health, DSM 6 and 7
		Key         jstr   `json:"drive_status_key"` // its health, newer DSM 7
		SmartStatus string `json:"smart_status"`
		Temp        jnum   `json:"temp"`
	} `json:"disks"`
	Pools jlist[struct {
		dsmPoolID
		Status  jstr `json:"status"`
		Summary jstr `json:"summary_status"`
		Raids   jlist[struct {
			Status jnum `json:"raidStatus"`
		}] `json:"raids"`
	}] `json:"storagePools"`
	Missing jlist[dsmPoolID] `json:"missing_pools"` // DSM 7: none of its drives is there
}

type dsmPoolID struct {
	ID    jstr `json:"id"`
	NumID jnum `json:"num_id"`
}

// poolName starts the name of a storage pool that is listed by itself.
const poolName = "스토리지 풀 "

func (p dsmPoolID) name() string {
	if p.NumID > 0 {
		return poolName + strconv.Itoa(int(p.NumID))
	}
	id := string(p.ID) // "pool_1", "reuse_1"
	return poolName + cmpOr(id[strings.LastIndexByte(id, '_')+1:], id, "?")
}

// DSM's words for the state of drives, volumes and storage pools. Synology
// documents them for its screens and for SNMP only; these come from the state
// tables inside DSM 6.2 and 7.0 and from recorded API answers up to DSM 7.4.
//
// Three outcomes: a problem raises an alert, a note is only shown, and
// everything else is fine. A problem means that data or redundancy is at
// risk or a drive fails; DSM's own "warning" is a note (it also warns about
// a drive for its age alone). A word that is not listed is shown as it is and
// never counts as healthy; it raises an alert only if it contains one of
// dsmBadStems.
type dsmState struct {
	level int    // 0 = no problem, 1 = problem, 2 = worse problem
	label string // empty = fine
}

var dsmDriveStates = map[string]dsmState{
	"normal": {}, "healthy": {}, "safe": {}, "acceptable": {},
	// No part of a pool: unused, a hot spare or a cache.
	"not_use": {}, "sys_partition_normal": {}, "hotspare": {},
	"unverified": {}, // not on Synology's compatibility list, no fault

	// Of no use to the pool, by the user's or a spare's doing.
	"deactivated":      {label: "비활성화됨"},
	"disknotsupported": {label: "지원되지 않는 드라이브"},
	"data_detected":    {label: "다른 풀의 드라이브"},

	"warning":        {label: "경고"},
	"unc":            {label: "불량 섹터 경고"},
	"unc_warning":    {label: "불량 섹터 경고"},
	"life_warning":   {label: "수명 경고"},
	"testing":        {label: "S.M.A.R.T. 테스트 중"},
	"perf_testing":   {label: "성능 테스트 중"},
	"secure_erasing": {label: "삭제 중"},
	"unknown":        {label: "상태를 알 수 없음"},

	"system_crashed":     {1, "시스템 파티션 실패"},
	"rootbackup_crashed": {1, "시스템 파티션 실패"},
	"degraded":           {1, "저하됨"}, // S.M.A.R.T.
	"crashed":            {2, "고장"},  // dropped from its pool
	"critical":           {2, "위험"},
	"failing":            {2, "고장 임박"},
	"damage":             {2, "비정상"},
	"danger":             {2, "비정상"},
	"test_fail":          {2, "테스트 실패"},
	"access_err":         {2, "접근 오류"},
	"disabled":           {2, "드라이브 슬롯이 꺼짐"}, // DSM gave up on the drive
}

// Volumes and pools share their words.
var dsmSpaceStates = map[string]dsmState{
	"normal": {}, "healthy": {}, "has_unverified_disk": {},
	"degrade": {1, "성능 저하 (드라이브 이상)"}, "degraded": {1, "성능 저하 (드라이브 이상)"},
	"error":         {1, "손상 가능성"},
	"cache_missing": {1, "SSD 캐시를 찾을 수 없음"},
	"danger":        {2, "위험"},
	"read_only":     {2, "읽기 전용"},
	"crashed":       {2, "손상됨"},
	"assemble_fail": {2, "조합 실패"},
	"missing":       {2, "드라이브를 찾을 수 없음"},
	"space_missing": {2, "볼륨을 찾을 수 없음"},

	// Why a volume is in "attention" (space_status, DSM 7).
	"attention": {label: "주의"}, "warning": {label: "주의"}, "fs_not_supported": {label: "주의"},
	"fs_almost_full":                {}, // the disk usage alert covers it
	"fs_btrfs_metadata_almost_full": {label: "메타데이터 공간 부족"},
	"disk_power_abnormal":           {label: "비정상 종료 감지"},
	"fs_fs_error":                   {2, "파일 시스템 오류"},
	"fs_bad_sector":                 {2, "불량 섹터"},

	"not_optimized":     {label: "최적화 필요"},
	"has_incompat_disk": {label: "호환되지 않는 드라이브"},
	"has_migrated_disk": {label: "다른 NAS에서 옮긴 드라이브"},
	"can_assemble":      {label: "조합 대기"}, "detected": {label: "다른 NAS의 풀"},

	// Running tasks. They take the place of the state proper.
	"repairing": {label: "복구 중"}, "rebuilding": {label: "복구 중"}, "cache_repairing": {label: "복구 중"},
	"replacing": {label: "드라이브 교체 중"}, "replace_partition": {label: "드라이브 교체 중"},
	"background_scrubbing": {label: "데이터 스크러빙 중"}, "data_scrubbing": {label: "데이터 스크러빙 중"}, "fs_scrubbing": {label: "데이터 스크러빙 중"},
	"background_optimizing": {label: "최적화 중"}, "initializing_inode_table": {label: "최적화 중"},
	"expanding": {label: "확장 중"}, "adding_disk": {label: "확장 중"}, "raid_reshaping": {label: "확장 중"}, "resize_filesystem": {label: "확장 중"},
	"expand_with_unalloc_size": {label: "확장 중"}, "expand_unfinished_shr": {label: "확장 중"},
	"migrating": {label: "RAID 변경 중"}, "migrate_to_shr2": {label: "RAID 변경 중"}, "convert_shr_to_pool": {label: "RAID 변경 중"},
	"raid_syncing": {label: "검사 중"}, "raid_parity_checking": {label: "검사 중"}, "disk_check": {label: "검사 중"},
	"assembling": {label: "조합 중"}, "raid_assembling": {label: "조합 중"},
	"creating": {label: "만드는 중"}, "deleting": {label: "제거 중"}, "deactivating": {label: "분리 중"}, "defrag": {label: "조각 모음 중"},
}

// dsmBadStems: an unlisted word with one of these can only be bad news. All
// words of DSM's tables that contain one are.
var dsmBadStems = []string{"crash", "degrad", "fail", "critical", "danger", "error", "missing", "read_only", "abnormal"}

// dsmVerdict is what DSM's words for one thing add up to. problem: it is
// broken, the higher the level the worse; note: worth showing, no failure.
// Both empty means fine, if known: at least one word was sent.
type dsmVerdict struct {
	level         int
	problem, note string
	known         bool
}

// dsmJudge weighs all the words DSM has for one thing; the worst wins, as on
// its own screen (a drive can be "crashed" in its pool while its health is
// "normal"). Fields this DSM does not send are empty and say nothing.
func dsmJudge(states map[string]dsmState, words ...string) (v dsmVerdict) {
	for _, w := range words {
		w = strings.ToLower(strings.TrimSpace(w))
		if w == "" {
			continue
		}
		st, listed := states[w]
		if !listed {
			st.label = w
			if slices.ContainsFunc(dsmBadStems, func(stem string) bool { return strings.Contains(w, stem) }) {
				st.level = 1
			} else if strings.HasPrefix(w, "background") {
				st.label = "작업 중"
			}
		}
		one := dsmVerdict{level: st.level, known: true}
		if st.level > 0 {
			one.problem = st.label
		} else {
			one.note = st.label
		}
		v = v.and(one)
	}
	return v
}

// and joins two verdicts: the worse problem, and a note only without one.
func (v dsmVerdict) and(o dsmVerdict) dsmVerdict {
	v.known = v.known || o.known
	if o.level > v.level {
		v.level, v.problem = o.level, o.problem
	}
	v.note = cmpOr(v.note, o.note)
	if v.level > 0 {
		v.note = ""
	}
	return v
}

// --------------------------------------------------------------- poller --

type nasConfig struct {
	hostID, kind, url, user, pin string
	secret                       []byte
}

type nasManager struct {
	srv     *Server
	mu      sync.Mutex
	cancels map[string]context.CancelFunc
	ctx     context.Context // set by RunBackground
}

func newNASManager(s *Server) *nasManager {
	return &nasManager{srv: s, cancels: map[string]context.CancelFunc{}, ctx: context.Background()}
}

func (m *nasManager) startAll(ctx context.Context) {
	m.mu.Lock()
	m.ctx = ctx
	m.mu.Unlock()
	rows, err := m.srv.db.QueryContext(ctx, "SELECT host_id, kind, url, username, secret_enc, cert_pin FROM nas")
	if err != nil {
		log.Printf("NAS 목록 로드 실패: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var n nasConfig
		if err := rows.Scan(&n.hostID, &n.kind, &n.url, &n.user, &n.secret, &n.pin); err != nil {
			log.Printf("NAS 목록 로드 실패: %v", err)
			return
		}
		m.start(n)
	}
}

func (m *nasManager) start(n nasConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cancel := m.cancels[n.hostID]; cancel != nil {
		cancel()
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.cancels[n.hostID] = cancel
	go m.run(ctx, n)
}

func (m *nasManager) stop(hostID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cancel := m.cancels[hostID]; cancel != nil {
		cancel()
		delete(m.cancels, hostID)
	}
}

func (m *nasManager) setErr(hostID, msg string) {
	st := m.srv.state
	st.mu.Lock()
	if h := st.hosts[hostID]; h != nil {
		h.sourceErr = msg
	}
	st.mu.Unlock()
}

func (m *nasManager) run(ctx context.Context, n nasConfig) {
	pass, err := openSecret(m.srv.cfg.SecretKey, n.hostID, n.secret)
	if err != nil {
		m.setErr(n.hostID, err.Error())
		log.Printf("NAS %s: %v", n.hostID, err)
		return
	}
	c := &dsmClient{base: strings.TrimRight(n.url, "/"), user: n.user, pass: pass, http: nasHTTPClient(n.pin)}
	defer c.logout()
	p := &nasPoll{c: c}

	backoff := nasFastEvery
	for {
		start := time.Now()
		err := p.poll(ctx, start)
		if err == nil {
			m.setErr(n.hostID, "")
			push := &proto.Push{Samples: []proto.Sample{p.sample}}
			sanitizeSample(&push.Samples[0]) // names and states come from the NAS
			if p.staticChanged {
				push.Static = p.static
				p.staticChanged = false
			}
			if m.srv.ingest(n.hostID, push, time.Now()) {
				p.staticChanged = true // server lost state: resend on the next poll
				p.slowAt, p.infoAt = time.Time{}, time.Time{}
			}
			backoff = nasFastEvery
		} else if ctx.Err() == nil {
			m.setErr(n.hostID, nasErrText(err))
			log.Printf("NAS %s 수집 실패: %v", n.url, err)
			// Wrong password etc.: back off so DSM's auto-block is not triggered.
			var de *dsmError
			if errors.As(err, &de) && de.code >= 400 {
				backoff = min(backoff*4, 30*time.Minute)
			} else {
				backoff = min(backoff*2, 5*time.Minute)
			}
		}
		wait := backoff
		if err == nil {
			wait = nasFastEvery
			if m.srv.state.Interval() == liveInterval {
				wait = nasLiveEvery
			}
			// Keep the cadence: the DSM round-trips count toward the interval.
			wait = max(wait-time.Since(start), 100*time.Millisecond)
		}
		// Sleep in short steps so a viewer opening the dashboard switches an
		// idle (10 s) poller to live polling at once.
		for end := time.Now().Add(wait); time.Now().Before(end); {
			if err == nil && m.srv.state.Interval() == liveInterval && time.Since(start) >= nasLiveEvery {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(min(250*time.Millisecond, time.Until(end))):
			}
		}
	}
}

// nasPoll keeps what is fetched less often than every poll.
type nasPoll struct {
	c             *dsmClient
	info          dsmInfo
	system        dsmSystem
	hostname      string
	storage       dsmStorage
	storageOK     bool // storage was read at least once (since this poller started)
	infoAt        time.Time
	slowAt        time.Time
	static        *proto.Static
	staticChanged bool
	sample        proto.Sample
	slowFresh     bool
}

func (p *nasPoll) poll(ctx context.Context, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if p.infoAt.IsZero() || now.Sub(p.infoAt) >= nasInfoEvery {
		if err := p.c.call(ctx, "SYNO.DSM.Info", "2", "getinfo", &p.info); err != nil {
			return err
		}
		var netw struct {
			ServerName string `json:"server_name"`
		}
		if p.c.call(ctx, "SYNO.Core.Network", "1", "get", &netw) == nil {
			p.hostname = netw.ServerName
		}
		p.infoAt = now
	}
	p.slowFresh = false
	if p.slowAt.IsZero() || now.Sub(p.slowAt) >= nasSlowEvery {
		// Not fatal: some models or accounts cannot read these.
		_ = p.c.call(ctx, "SYNO.Core.System", "3", "info", &p.system)
		var st dsmStorage
		// A NAS always has a drive: an answer without any is DSM being busy
		// or refusing, not "everything is gone" (that would resolve alerts).
		if p.c.call(ctx, "SYNO.Storage.CGI.Storage", "1", "load_info", &st) == nil && len(st.Disks)+len(st.Volumes) > 0 {
			p.storage, p.storageOK = st, true
		}
		p.slowAt, p.slowFresh = now, true
		p.rebuildStatic(now)
	}
	var u dsmUtil
	if err := p.c.call(ctx, "SYNO.Core.System.Utilization", "1", "get", &u); err != nil {
		return err
	}
	p.sample = p.buildSample(&u, now)
	return nil
}

// ownStatic copies p.static before it is changed: the previous value may
// already be held (and read concurrently) by State.
func (p *nasPoll) ownStatic() {
	c := *p.static
	c.NICs = append([]proto.NICInfo(nil), c.NICs...)
	p.static = &c
}

// bootJitter: boot time changes smaller than this are measurement noise.
const bootJitter = 5

func (p *nasPoll) rebuildStatic(now time.Time) {
	memKB := float64(0)
	st := &proto.Static{
		AgentVersion: "Synology DSM API",
		Hostname:     cmpOr(p.hostname, p.info.Model, "Synology"),
		OS:           "synology",
		OSVersion:    dsmVersion(p.info.Version),
		CPUModel:     strings.TrimSpace(strings.Join(nonEmpty(p.info.Model, strings.TrimSpace(p.system.CPUVendor+" "+p.system.CPUFamily+" "+p.system.CPUSeries)), " · ")),
		CPUCores:     int(p.system.CPUCores),
		CPUThreads:   int(p.system.CPUCores),
	}
	if p.info.RAM > 0 {
		memKB = float64(p.info.RAM) * 1024
	}
	st.MemTotal = uint64(memKB) * 1024
	// Uptime is relative to when it was read: info is fetched every 10
	// minutes, the system info (UpTime) in this slow poll.
	if up := float64(p.info.Uptime); up > 0 && !p.infoAt.IsZero() {
		st.BootTime = p.infoAt.Unix() - int64(up)
	} else if up := parseClock(p.system.UpTime); up > 0 {
		st.BootTime = now.Unix() - up
	}
	// Whole-second uptime and request latency move the result by a second
	// or two; keep the previous value so the static hash stays the same.
	if p.static != nil && p.static.BootTime > 0 && st.BootTime > 0 {
		if d := st.BootTime - p.static.BootTime; d >= -bootJitter && d <= bootJitter {
			st.BootTime = p.static.BootTime
		}
	}
	b, _ := json.Marshal(st)
	sum := sha256.Sum256(b)
	st.Hash = hex.EncodeToString(sum[:8])
	if p.static == nil || p.static.Hash != st.Hash || p.static.MemTotal != st.MemTotal {
		p.static, p.staticChanged = st, true
	}
}

func (p *nasPoll) buildSample(u *dsmUtil, now time.Time) proto.Sample {
	s := proto.Sample{TS: now.UnixMilli()}
	s.CPU = float64(u.CPU.User + u.CPU.System + u.CPU.Other)

	totalKB := float64(u.Memory.Size)
	if totalKB == 0 {
		totalKB = float64(u.Memory.TotalReal)
	}
	if totalKB > 0 {
		// Prefer the exact KB figures (real_usage is a rounded percentage):
		// used = usable RAM - free - buffers - page cache, as DSM shows it.
		var usedKB float64
		if real := float64(u.Memory.TotalReal); real > 0 {
			usedKB = max(0, real-float64(u.Memory.AvailReal+u.Memory.Buffer+u.Memory.Cached))
		} else if r := float64(u.Memory.RealUsage); r > 0 && r <= 100 {
			usedKB = totalKB * r / 100
		}
		s.MemUsed = uint64(usedKB * 1024)
		s.MemAvail = uint64((totalKB - usedKB) * 1024)
		s.MemCached = uint64(u.Memory.Cached) * 1024
		if p.static != nil && p.static.MemTotal == 0 {
			p.ownStatic()
			p.static.MemTotal, p.staticChanged = uint64(totalKB*1024), true
		}
	}
	if sw := float64(u.Memory.TotalSwap - u.Memory.AvailSwap); sw > 0 {
		s.SwapUsed = uint64(sw * 1024)
	}
	if p.static != nil && p.static.SwapTotal == 0 && u.Memory.TotalSwap > 0 {
		p.ownStatic()
		p.static.SwapTotal, p.staticChanged = uint64(u.Memory.TotalSwap)*1024, true
	}

	sawTotal := false
	for _, n := range u.Network {
		if n.Device == "total" {
			s.NetRx, s.NetTx, sawTotal = float64(n.RX), float64(n.TX), true
			continue
		}
		s.NICs = append(s.NICs, proto.NICRate{Name: n.Device, Rx: float64(n.RX), Tx: float64(n.TX), Up: true})
	}
	if p.static != nil && len(p.static.NICs) == 0 && len(s.NICs) > 0 {
		p.ownStatic()
		for _, n := range s.NICs {
			p.static.NICs = append(p.static.NICs, proto.NICInfo{Name: n.Name, Addrs: []string{}})
		}
		p.staticChanged = true
	}
	if !sawTotal {
		for _, n := range s.NICs {
			s.NetRx += n.Rx
			s.NetTx += n.Tx
		}
	}
	s.DiskRead, s.DiskWrite = float64(u.Disk.Total.Read), float64(u.Disk.Total.Write)

	if t := float64(p.system.SysTemp); t > 0 && t < 150 {
		s.TempCPU = &t
		s.Temps = []proto.Sensor{{Label: "시스템", C: t}}
	}
	for _, d := range p.storage.Disks {
		if t := float64(d.Temp); t > 0 && t < 150 {
			s.Temps = append(s.Temps, proto.Sensor{Label: cmpOr(d.Name, d.ID), C: t})
		}
	}
	// Not read yet (DSM busy on the first slow poll): send no disk or
	// S.M.A.R.T. list rather than empty ones, which would mean "none".
	if p.slowFresh && p.storageOK {
		s.Disks = p.storage.spaces()
		s.Smart = []proto.Smart{}
		for _, d := range p.storage.Disks {
			sm := proto.Smart{Device: cmpOr(d.Name, d.ID), Model: strings.TrimSpace(d.Vendor + " " + d.Model), Protocol: d.DiskType}
			overview, key, smartWord := healthWords(string(d.Overview), string(d.Key), d.SmartStatus)
			drive := dsmJudge(dsmDriveStates, d.Status, overview, key)
			smart := dsmJudge(dsmDriveStates, smartWord)
			all := drive.and(smart)
			sm.Note = all.note
			if smart.level <= drive.level { // else it fails S.M.A.R.T., which has its own text
				sm.Problem = drive.problem
			}
			if healthy := all.level == 0; !healthy || (all.known && all.note == "") {
				sm.Healthy = &healthy
			}
			if t := float64(d.Temp); t > 0 {
				sm.TempC = &t
			}
			s.Smart = append(s.Smart, sm)
		}
	}
	return s
}

// healthWords prepares DSM's three words for a drive's health. "unknown" in
// the details says nothing while DSM's overall verdict is known (it is content
// with a drive without S.M.A.R.T.). Without that verdict it stays: health that
// cannot be read any more is not good health. DSM 5 sends the progress of a
// running S.M.A.R.T. test ("90%").
func healthWords(overview, key, smart string) (string, string, string) {
	unknown := func(w string) bool { return strings.EqualFold(w, "unknown") }
	if strings.HasSuffix(smart, "%") {
		smart = "testing"
	}
	if overview != "" && !unknown(overview) {
		if unknown(key) {
			key = ""
		}
		if unknown(smart) {
			smart = ""
		}
	}
	return overview, key, smart
}

// spaces lists the volumes with their state, and pools that have something
// to say but no volume to say it on. The drives alone do not tell: a drive
// that is gone is not listed any more, and those left in its array are
// "normal".
func (st *dsmStorage) spaces() []proto.DiskUsage {
	out := []proto.DiskUsage{}
	pools := map[string]dsmVerdict{}
	for _, p := range st.Pools {
		var words []string
		for _, w := range []jstr{p.Status, p.Summary} {
			if w != "attention" { // repeats what a volume of it says
				words = append(words, string(w))
			}
		}
		// While a task runs, the words above name the task. The arrays
		// still tell whether a drive is missing.
		for _, r := range p.Raids {
			switch r.Status {
			case 2:
				words = append(words, "degrade")
			case 4:
				words = append(words, "crashed")
			}
		}
		pools[string(p.ID)] = dsmJudge(dsmSpaceStates, words...)
	}
	shown := map[string]bool{}
	for _, v := range st.Volumes {
		words := []string{v.Status, string(v.Summary)}
		// "attention" alone says little; DSM 7 adds the reason.
		if why := string(v.Space.v.Status); slices.Contains(words, "attention") {
			if _, listed := dsmSpaceStates[why]; listed {
				words = append(slices.DeleteFunc(words, func(w string) bool { return w == "attention" }), why)
			}
		}
		state := dsmJudge(dsmSpaceStates, words...).and(pools[string(v.PoolPath)])
		shown[string(v.PoolPath)] = true
		// A crashed volume comes without a size and a path, but has to be
		// seen, and under the same name as before.
		if v.Size.Total <= 0 && state.problem == "" && state.note == "" {
			continue
		}
		mount := cmpOr(v.VolPath, v.ID)
		if n, ok := strings.CutPrefix(mount, "volume_"); ok {
			mount = "/volume" + n
		}
		out = append(out, proto.DiskUsage{Mount: mount, Device: v.ID, FS: v.FSType,
			Total: uint64(max(0, v.Size.Total)), Used: uint64(max(0, v.Size.Used)), Problem: state.problem, Note: state.note})
	}
	for _, p := range st.Pools {
		if s := pools[string(p.ID)]; !shown[string(p.ID)] && (s.problem != "" || s.note != "") {
			out = append(out, proto.DiskUsage{Mount: p.name(), Device: string(p.ID), Problem: s.problem, Note: s.note})
		}
	}
	for _, p := range st.Missing {
		if _, listed := pools[string(p.ID)]; p.ID != "" && !listed {
			out = append(out, proto.DiskUsage{Mount: p.name(), Device: string(p.ID), Problem: dsmSpaceStates["missing"].label})
		}
	}
	return out
}

// parseClock turns DSM's "HHHH:MM:SS" uptime into seconds.
func parseClock(v string) int64 {
	parts := strings.Split(v, ":")
	if len(parts) != 3 {
		return 0
	}
	var total int64
	for _, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			return 0
		}
		total = total*60 + n
	}
	return total
}

func cmpOr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func nonEmpty(vals ...string) []string {
	var out []string
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}

// ---------------------------------------------------------------- handlers --

type nasRequest struct {
	URL      string `json:"url"`
	Username string `json:"username"`
	Password string `json:"password"`
	Pin      string `json:"pin"` // fingerprint the user accepted, if untrusted
}

func (r *nasRequest) normalize() error {
	r.URL = strings.TrimRight(strings.TrimSpace(r.URL), "/")
	if !strings.Contains(r.URL, "://") {
		r.URL = "https://" + r.URL
	}
	u, err := url.Parse(r.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || len(r.URL) > 512 {
		return errors.New("NAS 주소 형식이 올바르지 않습니다 (예: https://nas.lan:5001)")
	}
	if u.Path != "" && u.Path != "/" {
		return errors.New("NAS 주소에는 경로를 빼고 입력하세요 (예: https://nas.lan:5001)")
	}
	r.URL = u.Scheme + "://" + u.Host
	r.Username = strings.TrimSpace(r.Username)
	r.Pin = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(r.Pin), ":", ""))
	if r.Username == "" || r.Password == "" || len(r.Username) > 128 || len(r.Password) > 256 {
		return errors.New("DSM 아이디와 비밀번호를 입력하세요")
	}
	return nil
}

// check connects with the given settings and returns DSM's own name. An
// untrusted certificate that is not the accepted one (r.Pin) returns
// errUntrusted: also when the NAS has a new one, so that the user can compare
// its fingerprint and accept it.
func (r *nasRequest) check(ctx context.Context) (string, error) {
	trusted, fp, err := probeTLS(ctx, r.URL)
	if err != nil {
		return "", err
	}
	pin := ""
	if !trusted {
		if subtle.ConstantTimeCompare([]byte(r.Pin), []byte(fp)) != 1 {
			return "", &errUntrusted{fingerprint: fp}
		}
		pin = fp
	}
	r.Pin = pin
	c := &dsmClient{base: r.URL, user: r.Username, pass: r.Password, http: nasHTTPClient(pin)}
	defer c.logout()
	p := &nasPoll{c: c}
	if err := p.poll(ctx, time.Now()); err != nil {
		return "", err
	}
	return cmpOr(p.hostname, p.info.Model, "Synology"), nil
}

func (s *Server) writeNASError(w http.ResponseWriter, err error) {
	var ue *errUntrusted
	if errors.As(err, &ue) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": ue.Error(), "fingerprint": ue.fingerprint})
		return
	}
	var pc *errPinChanged
	if errors.As(err, &pc) {
		writeErr(w, http.StatusBadGateway, pc.Error())
		return
	}
	var ce *nasConnError
	var uerr *url.Error
	if errors.As(err, &ce) || errors.As(err, &uerr) {
		log.Printf("NAS 연결 확인 실패: %v", err)
		writeErr(w, http.StatusBadGateway, errNASUnreachable)
		return
	}
	writeErr(w, http.StatusBadGateway, err.Error())
}

func (s *Server) handleAddNAS(w http.ResponseWriter, r *http.Request) {
	var req nasRequest
	if err := decodeJSON(w, r, maxSmallBytes, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := req.normalize(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := secretAEAD(s.cfg.SecretKey); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	name, err := req.check(ctx)
	if err != nil {
		s.writeNASError(w, err)
		return
	}

	hostID := newUUID()
	sealed, err := sealSecret(s.cfg.SecretKey, hostID, req.Password)
	if err != nil {
		s.internalError(w, "seal", err)
		return
	}
	now := time.Now()
	unusable := tokenHash(randomToken(32)) // no agent can authenticate as a NAS host
	err = withTx(r.Context(), s.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO hosts (id, name, secret_hash, created_at) VALUES (?,?,?,?)`,
			hostID, name, unusable, now.Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(r.Context(), `INSERT INTO nas (host_id, kind, url, username, secret_enc, cert_pin, created_at) VALUES (?,?,?,?,?,?,?)`,
			hostID, "synology", req.URL, req.Username, sealed, req.Pin, now.Unix())
		return err
	})
	if err != nil {
		s.internalError(w, "add nas", err)
		return
	}
	h := &hostState{id: hostID, name: name, createdAt: now.Unix(), source: "synology"}
	copy(h.secretHash[:], unusable)
	s.state.add(h)
	s.nas.start(nasConfig{hostID: hostID, kind: "synology", url: req.URL, user: req.Username, pin: req.Pin, secret: sealed})
	s.logf("NAS 추가: %q (%s)", name, req.URL) // the name comes from the NAS
	writeJSON(w, http.StatusOK, map[string]string{"id": hostID, "name": name})
}

// handleUpdateNAS replaces the connection settings of an existing NAS host.
func (s *Server) handleUpdateNAS(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req nasRequest
	if err := decodeJSON(w, r, maxSmallBytes, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := req.normalize(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := secretAEAD(s.cfg.SecretKey); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if _, err := req.check(ctx); err != nil {
		s.writeNASError(w, err)
		return
	}
	sealed, err := sealSecret(s.cfg.SecretKey, id, req.Password)
	if err != nil {
		s.internalError(w, "seal", err)
		return
	}
	res, err := s.db.ExecContext(r.Context(), "UPDATE nas SET url=?, username=?, secret_enc=?, cert_pin=? WHERE host_id=?",
		req.URL, req.Username, sealed, req.Pin, id)
	if err != nil {
		s.internalError(w, "update nas", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusNotFound, "NAS가 없습니다")
		return
	}
	s.nas.start(nasConfig{hostID: id, kind: "synology", url: req.URL, user: req.Username, pin: req.Pin, secret: sealed})
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleGetNAS returns the connection settings (never the password).
func (s *Server) handleGetNAS(w http.ResponseWriter, r *http.Request) {
	var u, user, pin string
	err := s.db.QueryRowContext(r.Context(), "SELECT url, username, cert_pin FROM nas WHERE host_id=?", r.PathValue("id")).Scan(&u, &user, &pin)
	if err != nil {
		writeErr(w, http.StatusNotFound, "NAS가 없습니다")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": u, "username": user, "pin": pin})
}

// dsmVersion labels the version; DSM 7 already includes "DSM" in version_string.
func dsmVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "DSM") {
		return v
	}
	return "DSM " + v
}
