// wakeproxy is the front door of a service that sleeps: it starts the service's Deployment when a request or a
// connection comes in, forwards it, and stops the Deployment again after it has been idle. For backends without a
// GPU; GPU consumers have gpuproxy. One proxy per Deployment, in its namespace.
//
//	wakeproxy -namespace makeup -deployment makeup-search -route :8080=http://makeup-search-backend
//	wakeproxy -namespace neo4j -deployment neo4j -route :7474=http://neo4j-backend:7474 -route :7687=tcp://neo4j-backend:7687
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

type routes []string

func (r *routes) String() string     { return strings.Join(*r, ",") }
func (r *routes) Set(v string) error { *r = append(*r, v); return nil }

func main() {
	log.SetFlags(0)
	namespace := flag.String("namespace", "", "namespace of the Deployment (required)")
	deployment := flag.String("deployment", "", "Deployment to start and stop (required)")
	idle := flag.Duration("idle", 15*time.Minute, "stop the Deployment after this long without requests or connections")
	wakeTimeout := flag.Duration("wake-timeout", 3*time.Minute, "how long a caller waits for the backend to start")
	var rs routes
	flag.Var(&rs, "route", "LISTEN=http://host[:port] or LISTEN=tcp://host:port, repeatable (at least one)")
	flag.Parse()
	if *namespace == "" || *deployment == "" || len(rs) == 0 {
		log.Fatal("-namespace, -deployment and at least one -route are required")
	}
	k, err := inCluster(*namespace, *deployment)
	if err != nil {
		log.Fatal(err)
	}
	w := NewWaker(*namespace+"/"+*deployment, k, *idle, *wakeTimeout)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go w.Loop(ctx, 30*time.Second)

	var wg sync.WaitGroup
	for _, r := range rs {
		listen, target, ok := strings.Cut(r, "=")
		if !ok {
			log.Fatalf("-route %q: want LISTEN=URL", r)
		}
		wg.Add(1)
		switch {
		case strings.HasPrefix(target, "tcp://"):
			ln, err := net.Listen("tcp", listen)
			if err != nil {
				log.Fatal(err)
			}
			t := &TCPRoute{w: w, addr: strings.TrimPrefix(target, "tcp://")}
			go func() { defer wg.Done(); t.Serve(ctx, ln) }()
		case strings.HasPrefix(target, "http://"):
			h, err := NewHTTPRoute(w, target)
			if err != nil {
				log.Fatal(err)
			}
			srv := &http.Server{Addr: listen, Handler: h}
			go func() {
				<-ctx.Done()
				sc, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				srv.Shutdown(sc)
			}()
			go func() {
				defer wg.Done()
				if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
					log.Fatal(err)
				}
			}()
		default:
			log.Fatal(fmt.Errorf("-route %q: the target must start with http:// or tcp://", r))
		}
		log.Printf("%s: %s -> %s", w.name, listen, target)
	}
	log.Printf("%s stops after %s idle", w.name, *idle)
	wg.Wait()
}
