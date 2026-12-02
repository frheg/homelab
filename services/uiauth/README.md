# uiauth

The sign-in for kratos's web pages (Homepage, Athena, Grafana, the panel, the apps under a path).
Language: Go, per [conventions](../../docs/conventions.md).

Traefik's `platform-ui-login` middleware (forwardAuth) asks `GET /_auth/check` about every request:

- a valid session cookie for that address: through
- basic auth with a right user and password: through (programs such as athena-speaker)
- a page load: sent to the form at `/_auth/login`, then back to where it was going
- anything else (an API call, a POST): 401

The form is a plain HTML form, so password managers (Proton Pass, iCloud Keychain) fill it, with Face ID on a
phone. Users and passwords are the `basic-auth-users` secret (htpasswd, bcrypt), the same as the basic-auth on
the port-based UIs, so there is one password for both.

A session cookie is signed with a key made at start and holds the user, the address and an expiry. It has no
Expires, so closing the browser ends it; `-session` (default 12h) caps it when the browser stays open. A restart
of uiauth signs everyone out. The cookie is Secure on the hosts in `-https-hosts`; Traefik cannot tell http
from https behind tailscale serve, so the https address is named there.

More than 10 failed sign-ins in 15 minutes and every sign-in waits until the window has passed. `/_auth/logout`
signs out. Only Traefik may reach it (NetworkPolicy).

If uiauth is down, every page behind it answers 500. Port-based UIs (`http://kratos:84xx`) keep basic-auth.

    go test ./...
    scripts/push uiauth     build the image, push it, print the digest for platform/ui/uiauth.yaml
