package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const host = "kratos.example.ts.net:8443"

func newAuth(t *testing.T) (*Auth, *time.Time) {
	t.Helper()
	hash, _ := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	a, err := New(strings.NewReader("# users\nv1s:"+string(hash)+"\n"), time.Hour, []string{host})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }
	return a, &now
}

// checkReq is what Traefik's forwardAuth sends for a browser loading path on host.
func checkReq(path, cookie string) *http.Request {
	r := httptest.NewRequest("GET", "/_auth/check", nil)
	r.Header.Set("X-Forwarded-Host", host)
	r.Header.Set("X-Forwarded-Method", "GET")
	r.Header.Set("X-Forwarded-Uri", path)
	r.Header.Set("Accept", "text/html,application/xhtml+xml")
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
	}
	return r
}

func login(a *Auth, user, password, next, origin string) *httptest.ResponseRecorder {
	form := url.Values{"username": {user}, "password": {password}, "next": {next}}
	r := httptest.NewRequest("POST", "/_auth/login", strings.NewReader(form.Encode()))
	r.Host = host
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}

func serve(a *Auth, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}

func TestSignInFlow(t *testing.T) {
	a, now := newAuth(t)
	// no cookie: a page load goes to the form, with the way back
	w := serve(a, checkReq("/athena/?x=1", ""))
	if w.Code != http.StatusFound || w.Header().Get("Location") != "https://"+host+"/_auth/login?next="+url.QueryEscape("/athena/?x=1") {
		t.Fatalf("redirect: %d %q", w.Code, w.Header().Get("Location"))
	}
	// plain http on another address stays http there
	r := checkReq("/", "")
	r.Header.Set("X-Forwarded-Host", "kratos")
	if loc := serve(a, r).Header().Get("Location"); loc != "http://kratos/_auth/login?next=%2F" {
		t.Fatalf("http redirect: %q", loc)
	}
	// the form is fillable by a password manager
	body := serve(a, httptest.NewRequest("GET", "/_auth/login?next=/athena/", nil)).Body.String()
	for _, want := range []string{`autocomplete="username"`, `autocomplete="current-password"`, `value="/athena/"`} {
		if !strings.Contains(body, want) {
			t.Errorf("form lacks %s", want)
		}
	}
	w = login(a, "v1s", "secret", "/athena/", "https://"+host)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/athena/" {
		t.Fatalf("sign-in: %d %q", w.Code, w.Header().Get("Location"))
	}
	c := w.Result().Cookies()[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 0 || !c.Expires.IsZero() {
		t.Errorf("cookie: %+v", c)
	}
	if w := serve(a, checkReq("/athena/", c.Value)); w.Code != http.StatusOK {
		t.Fatalf("signed in but refused: %d", w.Code)
	}
	// the cookie is for its own address only
	r = checkReq("/", c.Value)
	r.Header.Set("X-Forwarded-Host", "kratos")
	if w := serve(a, r); w.Code == http.StatusOK {
		t.Error("cookie accepted on another host")
	}
	// tampered or expired cookies are refused
	if w := serve(a, checkReq("/", c.Value[:len(c.Value)-2]+"xx")); w.Code == http.StatusOK {
		t.Error("tampered cookie accepted")
	}
	*now = now.Add(61 * time.Minute)
	if w := serve(a, checkReq("/", c.Value)); w.Code == http.StatusOK {
		t.Error("expired cookie accepted")
	}
	// a cookie from before a restart (another key) is refused
	b, _ := newAuth(t)
	if w := serve(b, checkReq("/", a.sign("v1s", host, now.Add(time.Hour)))); w.Code == http.StatusOK {
		t.Error("cookie signed with another key accepted")
	}
}

func TestAPICallsGet401(t *testing.T) {
	a, _ := newAuth(t)
	r := checkReq("/athena/api/sessions", "")
	r.Header.Set("Accept", "application/json")
	if w := serve(a, r); w.Code != http.StatusUnauthorized {
		t.Errorf("API call: %d", w.Code)
	}
	r = checkReq("/athena/api/sessions", "")
	r.Header.Set("X-Forwarded-Method", "POST")
	if w := serve(a, r); w.Code != http.StatusUnauthorized {
		t.Errorf("POST: %d", w.Code)
	}
}

func TestBasicAuthForPrograms(t *testing.T) {
	a, _ := newAuth(t)
	r := checkReq("/athena/api/speakers/x/jobs", "")
	r.SetBasicAuth("v1s", "secret")
	if w := serve(a, r); w.Code != http.StatusOK {
		t.Fatalf("basic auth: %d", w.Code)
	}
	a.users["v1s"] = []byte("$2a$04$invalidinvalidinvalidinvalidinvalidinvalidinvalidinva") // the cache answers now
	if w := serve(a, r); w.Code != http.StatusOK {
		t.Errorf("cached basic auth: %d", w.Code)
	}
	r.SetBasicAuth("v1s", "wrong")
	if w := serve(a, r); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong basic auth: %d", w.Code)
	}
}

func TestFailuresAndLimit(t *testing.T) {
	a, now := newAuth(t)
	if w := login(a, "v1s", "wrong", "/", ""); !strings.HasSuffix(w.Header().Get("Location"), "&failed") || len(w.Result().Cookies()) != 0 {
		t.Fatalf("wrong password: %q", w.Header().Get("Location"))
	}
	if w := login(a, "nobody", "secret", "/", ""); !strings.HasSuffix(w.Header().Get("Location"), "&failed") {
		t.Fatal("unknown user signed in")
	}
	for range a.limit.max {
		login(a, "v1s", "wrong", "/", "")
	}
	// past the limit even the right password waits
	if w := login(a, "v1s", "secret", "/", ""); !strings.HasSuffix(w.Header().Get("Location"), "&busy") {
		t.Fatalf("limit: %q", w.Header().Get("Location"))
	}
	*now = now.Add(16 * time.Minute)
	if w := login(a, "v1s", "secret", "/", ""); w.Header().Get("Location") != "/" {
		t.Fatalf("after the window: %q", w.Header().Get("Location"))
	}
}

func TestCrossSiteAndRedirects(t *testing.T) {
	a, _ := newAuth(t)
	if w := login(a, "v1s", "secret", "/", "https://evil.example"); w.Code != http.StatusForbidden {
		t.Errorf("cross-site sign-in: %d", w.Code)
	}
	for _, next := range []string{"https://evil.example/", "//evil.example/", "/\\evil.example", "/_auth/logout", "athena", "/x\r\nSet-Cookie: a=b"} {
		if got := safeNext(next); got != "/" {
			t.Errorf("safeNext(%q) = %q", next, got)
		}
	}
	if got := safeNext("/grafana/d/x?from=now-1h"); got != "/grafana/d/x?from=now-1h" {
		t.Errorf("a normal path was changed: %q", got)
	}
}

func TestLogout(t *testing.T) {
	a, _ := newAuth(t)
	r := httptest.NewRequest("GET", "/_auth/logout", nil)
	r.Host = host
	w := serve(a, r)
	if c := w.Result().Cookies(); len(c) != 1 || c[0].MaxAge >= 0 {
		t.Fatalf("logout cookie: %+v", c)
	}
}

func TestUsersFile(t *testing.T) {
	for _, bad := range []string{"", "v1s:$apr1$md5hash", "no-colon"} {
		if _, err := New(strings.NewReader(bad), time.Hour, nil); err == nil {
			t.Errorf("accepted users %q", bad)
		}
	}
}
