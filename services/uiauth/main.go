// uiauth is the sign-in in front of kratos's web pages. Traefik asks it (forwardAuth) whether a request may pass.
// A browser signs in once on a form, which password managers fill, and gets a signed cookie for that address.
// Programs send basic auth with the same user and password.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	users := flag.String("users", "/etc/uiauth/users", "htpasswd file, bcrypt hashes (the basic-auth secret)")
	session := flag.Duration("session", 12*time.Hour, "longest a sign-in lasts; closing the browser ends it sooner")
	https := flag.String("https-hosts", "", "comma-separated hosts reached over https only (their cookie is Secure)")
	flag.Parse()

	f, err := os.Open(*users)
	if err != nil {
		log.Fatal(err)
	}
	a, err := New(f, *session, strings.Split(*https, ","))
	f.Close()
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: *addr, Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("uiauth on %s, %d users, sessions up to %s", *addr, len(a.users), *session)
	log.Fatal(srv.ListenAndServe())
}
