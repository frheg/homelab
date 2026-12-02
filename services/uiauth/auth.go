package main

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const cookieName = "kratos_session"

//go:embed login.html
var loginHTML string

var loginPage = template.Must(template.New("login").Parse(loginHTML))

// Auth answers Traefik's forwardAuth calls and serves the login form.
type Auth struct {
	users       map[string][]byte // name to bcrypt hash
	key         []byte            // signs session cookies; new on every start, so a restart signs everyone out
	session     time.Duration     // the longest a session lasts, even with the browser left open
	secureHosts map[string]bool   // hosts reached over https only: their cookie gets Secure
	limit       *limiter
	now         func() time.Time

	mu      sync.Mutex
	basicOK map[[32]byte]time.Time // checked basic-auth headers, so programs do not pay for bcrypt on every request
}

// New reads users as htpasswd lines (name:bcrypt-hash), the same file Traefik's basic-auth uses.
func New(users io.Reader, session time.Duration, secureHosts []string) (*Auth, error) {
	a := &Auth{users: map[string][]byte{}, key: make([]byte, 32), session: session, secureHosts: map[string]bool{},
		limit: &limiter{max: 10, window: 15 * time.Minute}, now: time.Now, basicOK: map[[32]byte]time.Time{}}
	sc := bufio.NewScanner(users)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, hash, ok := strings.Cut(line, ":")
		if !ok || !strings.HasPrefix(hash, "$2") {
			return nil, fmt.Errorf("users: want name:bcrypt-hash lines, got one for %q", name)
		}
		a.users[name] = []byte(hash)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(a.users) == 0 {
		return nil, fmt.Errorf("users: no users")
	}
	for _, h := range secureHosts {
		if h = strings.TrimSpace(h); h != "" {
			a.secureHosts[h] = true
		}
	}
	if _, err := rand.Read(a.key); err != nil {
		return nil, err
	}
	return a, nil
}

// Handler serves everything under /_auth, the one path on kratos that needs no login.
func (a *Auth) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /_auth/check", a.check)
	m.HandleFunc("GET /_auth/login", a.form)
	m.HandleFunc("POST /_auth/login", a.login)
	m.HandleFunc("GET /_auth/logout", a.logout)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	return m
}

// check is Traefik's forwardAuth: 200 lets the request through. The original request's headers (cookie,
// authorization) come along; its host, method and path come in X-Forwarded-*.
func (a *Auth) check(w http.ResponseWriter, r *http.Request) {
	host := r.Header.Get("X-Forwarded-Host")
	if c, err := r.Cookie(cookieName); err == nil && a.valid(c.Value, host) {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Header.Get("Authorization") != "" { // programs (athena-speaker, scripts) sign in with basic auth
		if a.basic(r) {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "wrong user or password", http.StatusUnauthorized)
		return
	}
	// a page load goes to the form; an API call gets 401, as a redirect to HTML would only confuse it
	method := r.Header.Get("X-Forwarded-Method")
	if (method == "" || method == http.MethodGet) && strings.Contains(r.Header.Get("Accept"), "text/html") {
		// absolute: Traefik resolves a relative Location against uiauth's own address, which the browser cannot reach
		form := &url.URL{Scheme: "http", Host: host, Path: "/_auth/login",
			RawQuery: "next=" + url.QueryEscape(safeNext(r.Header.Get("X-Forwarded-Uri")))}
		if a.secureHosts[host] || r.Header.Get("X-Forwarded-Proto") == "https" {
			form.Scheme = "https"
		}
		http.Redirect(w, r, form.String(), http.StatusFound)
		return
	}
	http.Error(w, "sign in at /_auth/login", http.StatusUnauthorized)
}

func (a *Auth) form(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	_ = loginPage.Execute(w, map[string]any{"Next": safeNext(r.URL.Query().Get("next")), "Failed": r.URL.Query().Has("failed"),
		"Busy": r.URL.Query().Has("busy")})
}

func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	// a form posted from another site is refused, so no other page can sign this browser in or out
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			http.Error(w, "cross-site sign-in refused", http.StatusForbidden)
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	next := safeNext(r.PostForm.Get("next"))
	back := "/_auth/login?next=" + url.QueryEscape(next)
	now := a.now()
	if a.limit.blocked(now) {
		log.Printf("sign-in refused: too many failures (from %s)", r.Header.Get("X-Forwarded-For"))
		http.Redirect(w, r, back+"&busy", http.StatusSeeOther)
		return
	}
	name := r.PostForm.Get("username")
	if !a.verify(name, r.PostForm.Get("password")) {
		a.limit.fail(now)
		log.Printf("sign-in failed for %q (from %s)", name, r.Header.Get("X-Forwarded-For"))
		http.Redirect(w, r, back+"&failed", http.StatusSeeOther)
		return
	}
	log.Printf("signed in: %s on %s (from %s)", name, r.Host, r.Header.Get("X-Forwarded-For"))
	// no Expires: a session cookie, gone when the browser closes; the signed expiry caps it
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: a.sign(name, r.Host, now.Add(a.session)), Path: "/",
		HttpOnly: true, Secure: a.secureHosts[r.Host], SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		Secure: a.secureHosts[r.Host], SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/_auth/login", http.StatusSeeOther)
}

// verify checks a name and password. An unknown name still costs a bcrypt compare, so timing does not tell
// which names exist.
func (a *Auth) verify(name, password string) bool {
	hash, ok := a.users[name]
	if !ok {
		hash = dummyHash
	}
	return bcrypt.CompareHashAndPassword(hash, []byte(password)) == nil && ok
}

var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("not a password"), bcrypt.DefaultCost)

func (a *Auth) basic(r *http.Request) bool {
	name, password, ok := r.BasicAuth()
	if !ok {
		return false
	}
	sum := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	now := a.now()
	a.mu.Lock()
	until, seen := a.basicOK[sum]
	a.mu.Unlock()
	if seen && now.Before(until) {
		return true
	}
	if a.limit.blocked(now) {
		return false
	}
	if !a.verify(name, password) {
		a.limit.fail(now)
		log.Printf("basic auth failed for %q (from %s)", name, r.Header.Get("X-Forwarded-For"))
		return false
	}
	a.mu.Lock()
	for k, t := range a.basicOK { // the map holds a handful of programs; drop what has run out
		if now.After(t) {
			delete(a.basicOK, k)
		}
	}
	a.basicOK[sum] = now.Add(5 * time.Minute)
	a.mu.Unlock()
	return true
}

// A session cookie is name|host|expiry, signed. The host is in it so a cookie made for one address is not
// accepted on another.
func (a *Auth) sign(name, host string, exp time.Time) string {
	payload := name + "|" + host + "|" + strconv.FormatInt(exp.Unix(), 10)
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(a.mac(payload))
}

func (a *Auth) valid(value, host string) bool {
	p, s, ok := strings.Cut(value, ".")
	if !ok {
		return false
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(p)
	sig, err2 := base64.RawURLEncoding.DecodeString(s)
	if err1 != nil || err2 != nil || !hmac.Equal(sig, a.mac(string(payload))) {
		return false
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 3 {
		return false
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	_, known := a.users[parts[0]]
	return err == nil && known && subtle.ConstantTimeCompare([]byte(parts[1]), []byte(host)) == 1 && a.now().Unix() < exp
}

func (a *Auth) mac(payload string) []byte {
	m := hmac.New(sha256.New, a.key)
	m.Write([]byte(payload))
	return m.Sum(nil)
}

// safeNext keeps the place to return to after signing in on this site: a path, never another host.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") ||
		strings.ContainsAny(next, "\r\n") || strings.HasPrefix(next, "/_auth/") {
		return "/"
	}
	return next
}

// limiter counts failed sign-ins for the whole service: past max in window, all sign-ins wait. There is one
// user, so a global limit is enough and cannot be dodged by changing address.
type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	fails  []time.Time
}

func (l *limiter) prune(now time.Time) {
	keep := l.fails[:0]
	for _, t := range l.fails {
		if now.Sub(t) < l.window {
			keep = append(keep, t)
		}
	}
	l.fails = keep
}

func (l *limiter) blocked(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)
	return len(l.fails) >= l.max
}

func (l *limiter) fail(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)
	l.fails = append(l.fails, now)
}
