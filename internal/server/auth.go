package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	sessionCookie = "mon_session"
	sessionTTL    = 7 * 24 * time.Hour
	loginMaxFails = 5 // per client address
	// loginMaxUserFails: failures for one account from any addresses. It
	// bounds guessing from many addresses (an IPv6 /64, a botnet); it does
	// not apply to a browser or address that signed in successfully before,
	// nor to a password change in a session, so it cannot be used to lock
	// the admin out.
	loginMaxUserFails = 10
	loginLockout      = 5 * time.Minute
	minPassword       = 10
	knownIPTTL        = 30 * 24 * time.Hour

	// deviceCookie marks a browser that signed in before (see knownDevice).
	deviceCookie     = "mon_device"
	deviceTTL        = 365 * 24 * time.Hour
	settingDeviceKey = "login_device_key"
)

// argon2id parameters: OWASP minimum (19 MiB, 2 passes). Logins are rare, so
// this costs nothing in steady state.
const (
	argonTime    = 2
	argonMemory  = 19 * 1024
	argonThreads = 1
	argonKeyLen  = 32
)

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func checkPassword(encoded, pw string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyHash makes unknown-user logins take as long as real ones.
var dummyHash, _ = hashPassword("timing-equaliser")

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func tokenHash(tok string) []byte {
	sum := sha256.Sum256([]byte(tok))
	return sum[:]
}

type user struct {
	ID       int64
	Username string
}

type ctxKey struct{}

func userFrom(r *http.Request) *user {
	u, _ := r.Context().Value(ctxKey{}).(*user)
	return u
}

// Auth handles accounts and browser sessions.
type Auth struct {
	db         *Store
	trustProxy bool

	mu    sync.Mutex
	fails map[string]*failRecord // "ip:<addr>" and "user:<name>"
	known map[string]time.Time   // addresses with a successful sign-in

	keyMu  sync.Mutex
	devKey []byte // HMAC key of device cookies, loaded on first use
}

type failRecord struct {
	n     int
	until time.Time
	last  time.Time
}

func NewAuth(db *Store, trustProxy bool) *Auth {
	return &Auth{db: db, trustProxy: trustProxy, fails: map[string]*failRecord{}, known: map[string]time.Time{}}
}

func (a *Auth) userCount(ctx context.Context) (int, error) {
	var n int
	err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&n)
	return n, err
}

func validCredentials(username, pw string) error {
	if l := len(strings.TrimSpace(username)); l < 1 || l > 64 {
		return errors.New("아이디는 1~64자여야 합니다")
	}
	if len([]rune(pw)) < minPassword {
		return fmt.Errorf("비밀번호는 %d자 이상이어야 합니다", minPassword)
	}
	if len(pw) > 256 {
		return errors.New("비밀번호가 너무 깁니다")
	}
	return nil
}

var errAccountExists = errors.New("이미 계정이 있습니다")

// withHashSlot runs fn while holding one of the hashSlots. Each argon2id
// hash allocates ~19 MiB: every hash shares this bound so a burst of
// requests cannot exhaust memory.
func withHashSlot(ctx context.Context, fn func()) error {
	select {
	case hashSlots <- struct{}{}:
		defer func() { <-hashSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	fn()
	return nil
}

func hashLimited(ctx context.Context, pw string) (h string, err error) {
	if serr := withHashSlot(ctx, func() { h, err = hashPassword(pw) }); serr != nil {
		return "", serr
	}
	return h, err
}

// CreateFirstUser succeeds only while no account exists.
func (a *Auth) CreateFirstUser(ctx context.Context, username, pw string) (int64, error) {
	if err := validCredentials(username, pw); err != nil {
		return 0, err
	}
	// The setup endpoint is public: answer before the expensive hash once
	// an account exists. The INSERT below still guards the race.
	if n, err := a.userCount(ctx); err != nil {
		return 0, err
	} else if n > 0 {
		return 0, errAccountExists
	}
	h, err := hashLimited(ctx, pw)
	if err != nil {
		return 0, err
	}
	// INSERT ... SELECT ... WHERE NOT EXISTS makes the check-and-create atomic,
	// so two simultaneous setup requests cannot both create an admin.
	res, err := a.db.ExecContext(ctx, `INSERT INTO users (username, pw_hash, created_at)
		SELECT ?, ?, ?`+a.db.fromDual()+` WHERE NOT EXISTS (SELECT 1 FROM users)`,
		strings.TrimSpace(username), h, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, errAccountExists
	}
	return res.LastInsertId()
}

// SetPassword is used by the password-change API and the reset command.
func (a *Auth) SetPassword(ctx context.Context, username, pw string) error {
	if err := validCredentials(username, pw); err != nil {
		return err
	}
	h, err := hashLimited(ctx, pw)
	if err != nil {
		return err
	}
	res, err := a.db.ExecContext(ctx, "UPDATE users SET pw_hash=? WHERE username=?", h, username)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("해당 계정이 없습니다")
	}
	// Changing the password signs out every other session.
	_, err = a.db.ExecContext(ctx, "DELETE FROM sessions WHERE user_id IN (SELECT id FROM users WHERE username=?)", username)
	return err
}

func ipKey(ip string) string { return "ip:" + ip }

func userKey(username string) string {
	u := strings.ToLower(strings.TrimSpace(username))
	if len(u) > 64 { // bound the key; real names are at most 64 bytes
		u = u[:64]
	}
	return "user:" + u
}

// locked: the address is locked, or the account is and the request is not
// trusted (a known device or a session) and this address has never signed
// in successfully.
func (a *Auth) locked(ip, username string, trusted bool, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	isLocked := func(k string) bool {
		f := a.fails[k]
		return f != nil && now.Before(f.until)
	}
	if isLocked(ipKey(ip)) {
		return true
	}
	if t, ok := a.known[ip]; trusted || ok && now.Sub(t) < knownIPTTL {
		return false
	}
	return isLocked(userKey(username))
}

func (a *Auth) recordFail(ip, username string, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	count := func(k string, limit int) {
		f := a.fails[k]
		if f == nil || now.Sub(f.last) > loginLockout {
			f = &failRecord{}
			a.fails[k] = f
		}
		f.n++
		f.last = now
		if f.n >= limit {
			f.until = now.Add(loginLockout)
			f.n = 0
		}
	}
	count(ipKey(ip), loginMaxFails)
	count(userKey(username), loginMaxUserFails)
	// Bound memory if someone sprays from many addresses or names.
	if len(a.fails) > 10000 {
		for k, v := range a.fails {
			if now.Sub(v.last) > loginLockout {
				delete(a.fails, k)
			}
		}
	}
}

func (a *Auth) loginOK(ip, username string, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.fails, ipKey(ip))
	delete(a.fails, userKey(username))
	a.known[ip] = now
	if len(a.known) > 1000 {
		for k, t := range a.known {
			if now.Sub(t) > knownIPTTL || len(a.known) > 1000 {
				delete(a.known, k)
			}
		}
	}
}

var hashSlots = make(chan struct{}, 2)

var errLocked = errors.New("로그인 시도가 너무 많습니다. 5분 후 다시 시도하세요")
var errBadLogin = errors.New("아이디 또는 비밀번호가 올바르지 않습니다")

// Login verifies credentials and returns a new session token. device is
// the browser's device cookie ("" if none).
func (a *Auth) Login(ctx context.Context, ip, username, pw, device string) (string, error) {
	id, err := a.verify(ctx, ip, username, pw, a.knownDevice(ctx, device, username, time.Now()))
	if err != nil {
		return "", err
	}
	return a.newSession(ctx, id)
}

// VerifyPassword checks a signed-in user's password (password change). The
// session proves the account, so only the per-address lock applies.
func (a *Auth) VerifyPassword(ctx context.Context, ip, username, pw string) error {
	_, err := a.verify(ctx, ip, username, pw, true)
	return err
}

// verify checks the password under the lockout rules; trusted skips the
// per-account lock (see locked).
func (a *Auth) verify(ctx context.Context, ip, username, pw string, trusted bool) (int64, error) {
	now := time.Now()
	if a.locked(ip, username, trusted, now) {
		return 0, errLocked
	}
	// Each argon2id check allocates ~19 MiB: bound how many run at once so
	// a burst of parallel logins cannot exhaust memory.
	select {
	case hashSlots <- struct{}{}:
		defer func() { <-hashSlots }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	if a.locked(ip, username, trusted, time.Now()) { // may have locked while waiting
		return 0, errLocked
	}
	var id int64
	var h string
	err := a.db.QueryRowContext(ctx, "SELECT id, pw_hash FROM users WHERE username=?", username).Scan(&id, &h)
	if errors.Is(err, sql.ErrNoRows) {
		checkPassword(dummyHash, pw)
		a.recordFail(ip, username, now)
		return 0, errBadLogin
	}
	if err != nil {
		return 0, err
	}
	if !checkPassword(h, pw) {
		a.recordFail(ip, username, now)
		return 0, errBadLogin
	}
	a.loginOK(ip, username, now)
	return id, nil
}

// A device cookie says "this browser signed in as this user before". It is
// not a credential: it only lifts the per-account lockout (the per-address
// lock and the password still apply), so someone failing logins for the
// admin's name elsewhere does not lock the admin out, also after a restart
// or from a new address. Signed with a key kept in the DB.
func (a *Auth) deviceToken(ctx context.Context, username string, issued int64) (string, error) {
	key, err := a.deviceKey(ctx)
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, key)
	fmt.Fprintf(m, "%s\n%d", userKey(username), issued)
	return strconv.FormatInt(issued, 10) + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil)), nil
}

// knownDevice: tok is a device cookie this server issued for username,
// less than deviceTTL ago.
func (a *Auth) knownDevice(ctx context.Context, tok, username string, now time.Time) bool {
	ts, _, ok := strings.Cut(tok, ".")
	issued, err := strconv.ParseInt(ts, 10, 64)
	if !ok || err != nil || now.Sub(time.Unix(issued, 0)) > deviceTTL {
		return false
	}
	want, err := a.deviceToken(ctx, username, issued)
	return err == nil && hmac.Equal([]byte(tok), []byte(want))
}

// setDeviceCookie (re)issues the device cookie after a successful login.
func (a *Auth) setDeviceCookie(w http.ResponseWriter, r *http.Request, username string) {
	tok, err := a.deviceToken(r.Context(), username, time.Now().Unix())
	if err != nil {
		log.Printf("로그인 기기 표시를 만들지 못했습니다: %v", err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     deviceCookie,
		Value:    tok,
		Path:     "/api/auth/login",
		MaxAge:   int(deviceTTL.Seconds()),
		HttpOnly: true,
		Secure:   a.isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
}

// deviceKey loads the device-cookie key, creating it on first use.
func (a *Auth) deviceKey(ctx context.Context) ([]byte, error) {
	a.keyMu.Lock()
	defer a.keyMu.Unlock()
	if a.devKey != nil {
		return a.devKey, nil
	}
	var v string
	err := a.db.QueryRowContext(ctx, "SELECT v FROM settings WHERE k=?", settingDeviceKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		// Only one INSERT can win; read back whichever did.
		if _, err = a.db.ExecContext(ctx, "INSERT INTO settings (k, v) SELECT ?, ?"+a.db.fromDual()+
			" WHERE NOT EXISTS (SELECT 1 FROM settings WHERE k=?)", settingDeviceKey, randomToken(32), settingDeviceKey); err == nil {
			err = a.db.QueryRowContext(ctx, "SELECT v FROM settings WHERE k=?", settingDeviceKey).Scan(&v)
		}
	}
	if err != nil {
		return nil, err
	}
	a.devKey = []byte(v)
	return a.devKey, nil
}

func (a *Auth) newSession(ctx context.Context, userID int64) (string, error) {
	tok := randomToken(32)
	now := time.Now()
	_, err := a.db.ExecContext(ctx, "INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?,?,?,?)",
		tokenHash(tok), userID, now.Unix(), now.Add(sessionTTL).Unix())
	return tok, err
}

func (a *Auth) Logout(ctx context.Context, tok string) {
	_, _ = a.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash=?", tokenHash(tok))
}

// sessionUser returns the signed-in user, nil (and no error) if the session
// does not exist or expired, or an error if the DB could not be asked: a
// DB hiccup must not look like a logout.
func (a *Auth) sessionUser(ctx context.Context, tok string) (*user, error) {
	if tok == "" {
		return nil, nil
	}
	var u user
	err := a.db.QueryRowContext(ctx, `SELECT u.id, u.username FROM sessions s JOIN users u ON u.id=s.user_id
		WHERE s.token_hash=? AND s.expires_at > ?`, tokenHash(tok), time.Now().Unix()).Scan(&u.ID, &u.Username)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

const errDBUnavailable = "서버가 DB에 연결할 수 없습니다. 잠시 후 다시 시도하세요"

func (a *Auth) setCookie(w http.ResponseWriter, r *http.Request, tok string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    tok,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   a.isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
}

func (a *Auth) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return a.trustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// clientIP uses X-Forwarded-For only behind a trusted reverse proxy; otherwise
// a client could pick any address and dodge the login lockout.
func (a *Auth) clientIP(r *http.Request) string {
	if a.trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host := r.RemoteAddr
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	return strings.Trim(host, "[]")
}

// Require wraps browser routes: valid session needed.
func (a *Auth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		var u *user
		if err == nil {
			if u, err = a.sessionUser(r.Context(), c.Value); err != nil {
				log.Printf("세션 확인 실패: %v", err)
				writeErr(w, http.StatusServiceUnavailable, errDBUnavailable)
				return
			}
		}
		if u == nil {
			writeErr(w, http.StatusUnauthorized, "로그인이 필요합니다")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
	})
}

// ResetPassword is the offline recovery path (`monitoring-server reset-password`).
func ResetPassword(ctx context.Context, sqlDB *Store, username, pw string) error {
	return NewAuth(sqlDB, false).SetPassword(ctx, username, pw)
}
