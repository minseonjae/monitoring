package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Failures for one account from many addresses lock it, except for an
// address that signed in successfully before.
func TestLoginThrottlePerUsername(t *testing.T) {
	ctx := context.Background()
	_, _, db := newTestServer(t)
	a := NewAuth(db, false)
	const pw = "correct-horse-1"
	if _, err := a.CreateFirstUser(ctx, "admin", pw); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Login(ctx, "10.0.0.1", "admin", pw, ""); err != nil {
		t.Fatal(err)
	}
	for i := range loginMaxUserFails {
		if _, err := a.Login(ctx, fmt.Sprintf("192.0.2.%d", i), "Admin", "wrong-password", ""); !errors.Is(err, errBadLogin) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, err := a.Login(ctx, "192.0.2.200", "admin", pw, ""); !errors.Is(err, errLocked) {
		t.Fatalf("account not locked for a new address: %v", err)
	}
	if _, err := a.Login(ctx, "10.0.0.1", "admin", pw, ""); err != nil {
		t.Fatalf("known address locked out: %v", err)
	}
	// Per address, whatever the name.
	for range loginMaxFails {
		_, _ = a.Login(ctx, "198.51.100.1", "someone", "wrong-password", "")
	}
	if _, err := a.Login(ctx, "198.51.100.1", "admin", pw, ""); !errors.Is(err, errLocked) {
		t.Fatalf("address not locked: %v", err)
	}
}

// Someone failing logins for the admin's name from many addresses locks
// the account only for strangers: a browser that signed in before (device
// cookie, also after a restart and from a new address) and a password
// change in a session still work.
func TestAccountLockSparesKnownDevices(t *testing.T) {
	ctx := context.Background()
	_, _, db := newTestServer(t)
	a := NewAuth(db, false)
	const pw = "correct-horse-1"
	if _, err := a.CreateFirstUser(ctx, "admin", pw); err != nil {
		t.Fatal(err)
	}
	dev, err := a.deviceToken(ctx, "admin", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	a = NewAuth(db, false) // restart: no known addresses, key from the DB
	for i := range loginMaxUserFails {
		_, _ = a.Login(ctx, fmt.Sprintf("203.0.113.%d", i), "admin", "wrong-password", "")
	}
	if _, err := a.Login(ctx, "192.168.1.10", "admin", pw, ""); !errors.Is(err, errLocked) {
		t.Fatalf("stranger not locked out: %v", err)
	}
	other, _ := a.deviceToken(ctx, "someone", time.Now().Unix())
	for _, bad := range []string{"1.x", other, dev + "x"} {
		if _, err := a.Login(ctx, "192.168.1.10", "admin", pw, bad); !errors.Is(err, errLocked) {
			t.Fatalf("cookie %q let a stranger in: %v", bad, err)
		}
	}
	if err := a.VerifyPassword(ctx, "192.168.1.11", "admin", pw); err != nil {
		t.Fatalf("password change in a session refused: %v", err)
	}
	if _, err := a.Login(ctx, "192.168.1.12", "admin", pw, dev); err != nil {
		t.Fatalf("known browser locked out: %v", err)
	}
	if _, err := a.Login(ctx, "192.168.1.13", "admin", "wrong-password", dev); !errors.Is(err, errBadLogin) {
		t.Fatalf("known browser with a wrong password: %v", err)
	}
}

// A DB failure while checking the session is not a logout.
func TestRequireDBDown(t *testing.T) {
	_, _, db := newTestServer(t)
	a := NewAuth(db, false)
	db.Close()
	req := httptest.NewRequest("GET", "/api/hosts", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "tok"})
	rec := httptest.NewRecorder()
	a.Require(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("handler ran") })).ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", rec.Code)
	}
	if _, err := a.sessionUser(context.Background(), "tok"); err == nil {
		t.Fatal("sessionUser hid the DB error")
	}
}
