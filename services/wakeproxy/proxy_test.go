package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeScaler is a Deployment whose backend answers once it has a replica.
type fakeScaler struct {
	mu       sync.Mutex
	replicas int
	paused   bool
	scales   atomic.Int64
	lag      time.Duration // how long the backend takes to answer after a scale up
	upAt     time.Time
}

func (f *fakeScaler) Replicas(ctx context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.replicas, nil
}

func (f *fakeScaler) Scale(ctx context.Context, n int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scales.Add(1)
	if n > 0 && f.replicas == 0 {
		f.upAt = time.Now().Add(f.lag)
	}
	f.replicas = n
	return nil
}

func (f *fakeScaler) Paused(ctx context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paused, nil
}

func (f *fakeScaler) answers() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.replicas > 0 && !time.Now().Before(f.upAt)
}

func newWaker(f *fakeScaler, idle time.Duration) *Waker {
	w := NewWaker("test/app", f, idle, 2*time.Second)
	w.dial = func(ctx context.Context, addr string) error {
		if f.answers() {
			return nil
		}
		return &net.OpError{Op: "dial", Err: io.EOF}
	}
	return w
}

func route(t *testing.T, w *Waker) *HTTPRoute {
	t.Helper()
	be := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { io.WriteString(rw, "hello "+r.URL.Path) }))
	t.Cleanup(be.Close)
	r, err := NewHTTPRoute(w, be.URL)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAPICallWakesAndWaits(t *testing.T) {
	f := &fakeScaler{lag: 300 * time.Millisecond}
	r := route(t, newWaker(f, time.Minute))
	rw := httptest.NewRecorder()
	r.ServeHTTP(rw, httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader("{}")))
	if rw.Code != 200 || rw.Body.String() != "hello /v1/audio/speech" {
		t.Fatalf("code=%d body=%q", rw.Code, rw.Body.String())
	}
	if n, _ := f.Replicas(context.Background()); n != 1 {
		t.Fatalf("replicas = %d, want 1", n)
	}
}

func TestRunningBackendIsNotScaled(t *testing.T) {
	f := &fakeScaler{replicas: 1}
	r := route(t, newWaker(f, time.Minute))
	for i := 0; i < 3; i++ {
		rw := httptest.NewRecorder()
		r.ServeHTTP(rw, httptest.NewRequest("GET", "/api/health", nil))
		if rw.Code != 200 {
			t.Fatalf("code=%d", rw.Code)
		}
	}
	if f.scales.Load() != 0 {
		t.Fatalf("scaled %d times, want 0", f.scales.Load())
	}
}

func TestBrowserGetsStartingPage(t *testing.T) {
	f := &fakeScaler{lag: 5 * time.Second}
	w := newWaker(f, time.Minute)
	r := route(t, w)
	req := httptest.NewRequest("GET", "/makeup/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	rw := httptest.NewRecorder()
	start := time.Now()
	r.ServeHTTP(rw, req)
	if rw.Code != 503 || !strings.Contains(rw.Body.String(), "Starting test/app") || !strings.Contains(rw.Body.String(), `http-equiv="refresh"`) {
		t.Fatalf("code=%d body=%q", rw.Code, rw.Body.String())
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("the page took %s, it must answer at once", time.Since(start))
	}
	if n, _ := f.Replicas(context.Background()); n != 1 {
		t.Fatalf("replicas = %d, want 1 (the wake goes on in the background)", n)
	}
}

func TestPausedIsNotWoken(t *testing.T) {
	f := &fakeScaler{paused: true}
	r := route(t, newWaker(f, time.Minute))
	rw := httptest.NewRecorder()
	r.ServeHTTP(rw, httptest.NewRequest("GET", "/", nil))
	if rw.Code != 503 || rw.Header().Get("Retry-After") == "" {
		t.Fatalf("code=%d retry-after=%q", rw.Code, rw.Header().Get("Retry-After"))
	}
	if f.scales.Load() != 0 {
		t.Fatal("a paused Deployment was scaled")
	}
}

func TestWakeTimesOut(t *testing.T) {
	f := &fakeScaler{lag: time.Hour}
	w := newWaker(f, time.Minute)
	w.wakeTimeout = 200 * time.Millisecond
	if err := w.Wake(context.Background(), "x:1"); err == nil {
		t.Fatal("want a timeout")
	}
}

func TestSleepAfterIdle(t *testing.T) {
	f := &fakeScaler{replicas: 1}
	w := newWaker(f, time.Minute)
	clock := time.Now()
	w.now = func() time.Time { return clock }
	w.touch()
	clock = clock.Add(30 * time.Second)
	w.Sleep(context.Background())
	if n, _ := f.Replicas(context.Background()); n != 1 {
		t.Fatal("stopped before the idle time")
	}
	clock = clock.Add(31 * time.Second)
	w.Sleep(context.Background())
	if n, _ := f.Replicas(context.Background()); n != 0 {
		t.Fatal("still running after the idle time")
	}
}

func TestNoSleepWhileActive(t *testing.T) {
	f := &fakeScaler{replicas: 1}
	w := newWaker(f, time.Minute)
	clock := time.Now()
	w.now = func() time.Time { return clock }
	w.begin() // a long request or an open connection
	clock = clock.Add(time.Hour)
	w.Sleep(context.Background())
	if n, _ := f.Replicas(context.Background()); n != 1 {
		t.Fatal("stopped while in use")
	}
	w.end()
	clock = clock.Add(2 * time.Minute)
	w.Sleep(context.Background())
	if n, _ := f.Replicas(context.Background()); n != 0 {
		t.Fatal("still running after the last use plus the idle time")
	}
}

func TestConcurrentCallersScaleOnce(t *testing.T) {
	f := &fakeScaler{lag: 200 * time.Millisecond}
	r := route(t, newWaker(f, time.Minute))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rw := httptest.NewRecorder()
			r.ServeHTTP(rw, httptest.NewRequest("POST", "/x", nil))
			if rw.Code != 200 {
				t.Errorf("code=%d", rw.Code)
			}
		}()
	}
	wg.Wait()
	if f.scales.Load() != 1 {
		t.Fatalf("scaled %d times, want 1", f.scales.Load())
	}
}

func TestTCPRoutePassesBytes(t *testing.T) {
	be, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	go func() {
		c, err := be.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b := make([]byte, 4)
		io.ReadFull(c, b)
		c.Write([]byte("pong:" + string(b)))
	}()
	f := &fakeScaler{replicas: 1}
	w := newWaker(f, time.Minute)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go (&TCPRoute{w: w, addr: be.Addr().String()}).Serve(ctx, ln)
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("ping"))
	c.(*net.TCPConn).CloseWrite()
	got, _ := io.ReadAll(c)
	if string(got) != "pong:ping" {
		t.Fatalf("got %q", got)
	}
}
