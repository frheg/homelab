# wakeproxy

The front door of a service that sleeps. It is the service's Service; the service itself is `<name>-backend`. On a
request (HTTP) or a connection (TCP) it scales the Deployment to 1 if it is at 0 and waits until the backend answers,
then forwards. After `-idle` (default 15m) with no request in flight, no open connection and none started, it scales
the Deployment to 0. For backends without a GPU; GPU consumers have gpuproxy and the arbiter.

- API callers wait for the start (up to `-wake-timeout`, default 3m), then get 503 with Retry-After.
- A browser asking for a page (GET with `Accept: text/html`) gets a short "Starting ..." page at once that reloads
  itself every 3 s, instead of a tab that hangs.
- TCP routes (Neo4j's Bolt) pass bytes through; an open connection counts as use.
- A Deployment that gpuctl paused for a GPU consumer (annotation `gpu.kratos/paused-replicas`) is left stopped: the
  caller gets 503 until the consumer lets go.
- The manifest must not set `replicas` on the Deployment: the proxy owns it (as gpuctl does for GPU consumers).
- It needs `get` on the Deployment and `get, patch` on its `scale`, nothing else, and egress to the backend and to
  the Kubernetes API (port 6443).

Usage:

    wakeproxy -namespace makeup -deployment makeup-search -route :8080=http://makeup-search-backend
    wakeproxy -namespace neo4j -deployment neo4j -route :7474=http://neo4j-backend:7474 -route :7687=tcp://neo4j-backend:7687

Language: Go, standard library only (three API calls need no client-go). Image: `nix build .#image-wakeproxy`,
pushed with `scripts/push wakeproxy`.

In use (2026-12-07): makeup-search in makeup and makeup-demo, neo4j, Athena's speech (60m idle) and pose.
