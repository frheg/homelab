package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Scaler starts and stops the one Deployment behind the proxy.
type Scaler interface {
	Replicas(ctx context.Context) (int, error)
	Scale(ctx context.Context, n int) error
	// Paused is true while gpuctl keeps the Deployment stopped (gpu.kratos/paused-replicas): a model that needs its
	// RAM holds the GPU. Waking it then would only fight the arbiter.
	Paused(ctx context.Context) (bool, error)
}

// ErrPaused means the backend may not run now.
var ErrPaused = errors.New("paused while the GPU runs a model that needs its memory")

// Waker keeps one Deployment running while it is used and stops it when it has been idle. It is shared by every
// route (an HTTP and a TCP port of the same backend count as one).
type Waker struct {
	name        string
	sc          Scaler
	idle        time.Duration
	wakeTimeout time.Duration
	now         func() time.Time
	dial        func(ctx context.Context, addr string) error // can the backend be reached at addr

	active atomic.Int64 // requests and connections in flight
	last   atomic.Int64 // unix nanos of the last activity

	mu     sync.Mutex // one wake at a time; the others wait for its result
	upTill time.Time  // the backend answered recently: skip the check until then
}

func NewWaker(name string, sc Scaler, idle, wakeTimeout time.Duration) *Waker {
	w := &Waker{name: name, sc: sc, idle: idle, wakeTimeout: wakeTimeout, now: time.Now,
		dial: func(ctx context.Context, addr string) error {
			c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", addr)
			if err == nil {
				c.Close()
			}
			return err
		}}
	w.touch() // a fresh proxy gives the backend one idle period before it may stop it
	return w
}

func (w *Waker) touch() { w.last.Store(w.now().UnixNano()) }

func (w *Waker) begin() { w.active.Add(1); w.touch() }
func (w *Waker) end()   { w.active.Add(-1); w.touch() }

// down forgets that the backend was up, e.g. after a failed request.
func (w *Waker) down() {
	w.mu.Lock()
	w.upTill = time.Time{}
	w.mu.Unlock()
}

// Wake makes sure the backend runs and answers at addr, scaling it up if it is stopped. It blocks until it answers,
// the wake timeout passes or ctx ends.
func (w *Waker) Wake(ctx context.Context, addr string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.now().Before(w.upTill) {
		return nil
	}
	if w.dial(ctx, addr) == nil {
		w.upTill = w.now().Add(10 * time.Second)
		return nil
	}
	paused, err := w.sc.Paused(ctx)
	if err != nil {
		return fmt.Errorf("read %s: %w", w.name, err)
	}
	if paused {
		return ErrPaused
	}
	n, err := w.sc.Replicas(ctx)
	if err != nil {
		return fmt.Errorf("read %s: %w", w.name, err)
	}
	if n == 0 {
		log.Printf("waking %s", w.name)
		if err := w.sc.Scale(ctx, 1); err != nil {
			return fmt.Errorf("start %s: %w", w.name, err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, w.wakeTimeout)
	defer cancel()
	for {
		if w.dial(ctx, addr) == nil {
			w.upTill = w.now().Add(10 * time.Second)
			return nil
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return fmt.Errorf("%s did not answer in time: %w", w.name, ctx.Err())
		}
	}
}

// Sleep stops the backend when nothing has used it for the idle time. Run it every so often.
func (w *Waker) Sleep(ctx context.Context) {
	if w.active.Load() > 0 || w.now().Sub(time.Unix(0, w.last.Load())) < w.idle {
		return
	}
	n, err := w.sc.Replicas(ctx)
	if err != nil {
		log.Printf("read %s: %v", w.name, err)
		return
	}
	if n == 0 {
		return
	}
	// a request may have started since the check above; it would wake the backend again, which is safe
	log.Printf("%s idle for %s, stopping it", w.name, w.idle)
	if err := w.sc.Scale(ctx, 0); err != nil {
		log.Printf("stop %s: %v", w.name, err)
		return
	}
	w.down()
}

// Loop runs Sleep until ctx ends.
func (w *Waker) Loop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			w.Sleep(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// HTTPRoute forwards HTTP requests to the backend, waking it first. A browser asking for a page gets a short
// "starting" page that reloads itself instead of a tab that hangs; other callers wait.
type HTTPRoute struct {
	w       *Waker
	addr    string // host:port the backend is checked at
	backend *httputil.ReverseProxy
}

func NewHTTPRoute(w *Waker, backendURL string) (*HTTPRoute, error) {
	u, err := url.Parse(backendURL)
	if err != nil {
		return nil, err
	}
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), "80")
	}
	rp := httputil.NewSingleHostReverseProxy(u)
	rp.FlushInterval = -1 // stream as it comes (generated text, events)
	r := &HTTPRoute{w: w, addr: addr, backend: rp}
	rp.ErrorHandler = func(rw http.ResponseWriter, req *http.Request, err error) {
		w.down()
		if errors.Is(err, context.Canceled) {
			return
		}
		log.Printf("backend error: %v", err)
		http.Error(rw, "backend error: "+err.Error(), http.StatusBadGateway)
	}
	return r, nil
}

func (r *HTTPRoute) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/_wakeproxy/healthz" {
		io.WriteString(rw, "ok\n")
		return
	}
	r.w.begin()
	defer r.w.end()
	if wantsPage(req) {
		// answer at once: wake in the background and let the page reload until the backend is up
		ctx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
		err := r.w.Wake(ctx, r.addr)
		cancel()
		if err != nil {
			if errors.Is(err, ErrPaused) {
				unavailable(rw, err)
				return
			}
			go func() {
				r.w.begin()
				defer r.w.end()
				if err := r.w.Wake(context.Background(), r.addr); err != nil {
					log.Printf("wake: %v", err)
				}
			}()
			starting(rw, r.w.name)
			return
		}
	} else if err := r.w.Wake(req.Context(), r.addr); err != nil {
		if errors.Is(err, context.Canceled) {
			return // the caller went away while waiting
		}
		unavailable(rw, err)
		return
	}
	r.backend.ServeHTTP(rw, req)
}

// wantsPage: a browser navigating to a page (not an API call or an asset fetch).
func wantsPage(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html")
}

func unavailable(rw http.ResponseWriter, err error) {
	rw.Header().Set("Retry-After", "10")
	http.Error(rw, err.Error(), http.StatusServiceUnavailable)
}

func starting(rw http.ResponseWriter, name string) {
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Retry-After", "3")
	rw.Header().Set("Cache-Control", "no-store")
	rw.WriteHeader(http.StatusServiceUnavailable)
	n := html.EscapeString(name)
	fmt.Fprintf(rw, `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="3"><title>Starting %s</title>
<body style="font:16px system-ui;margin:3em;color:#444"><p>Starting %s. This page reloads by itself; it takes up to a minute.</p>`, n, n)
}

// TCPRoute passes a plain TCP port through (Neo4j's Bolt), waking the backend when a connection comes in.
type TCPRoute struct {
	w    *Waker
	addr string
}

func (t *TCPRoute) Serve(ctx context.Context, ln net.Listener) {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("accept: %v", err)
			continue
		}
		go t.handle(ctx, c)
	}
}

func (t *TCPRoute) handle(ctx context.Context, c net.Conn) {
	defer c.Close()
	t.w.begin()
	defer t.w.end()
	if err := t.w.Wake(ctx, t.addr); err != nil {
		log.Printf("wake for a connection: %v", err)
		return
	}
	b, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", t.addr)
	if err != nil {
		t.w.down()
		log.Printf("dial %s: %v", t.addr, err)
		return
	}
	defer b.Close()
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		io.Copy(dst, src)
		if tc, ok := dst.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(b, c)
	go pipe(c, b)
	<-done
	<-done
}
