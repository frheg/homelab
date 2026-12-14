# Daily use

## Start and stop

k3s starts at boot. Workloads start by themselves only for the GPU default (llm).

    sudo systemctl start k3s     # only if you stopped it, about 30 s until Ready
    sudo systemctl stop k3s

## Look at the cluster

    kubectl get pods -A          # needs ~/.kube/config
    http://kratos/               # Homepage, user v1s, password in ~/.config/homelab/ui-password
    http://kratos/headlamp/      # needs the trailing slash, then a token
    http://kratos/panel/         # buttons: reserve the GPU, switch it, start and stop profiles
    http://kratos/grafana/       # dashboards (docs/monitoring.md)
    https://kratos.tail2124d4.ts.net:8443/          # the same pages over https (phones; Athena's live mode needs it)
    https://kratos.tail2124d4.ts.net:8443/athena/   # Athena
    https://kratos.tail2124d4.ts.net:8443/_auth/logout   # sign out

The pages under a path sign in on a form (services/uiauth), which password managers fill. Closing the browser
signs you out, and a sign-in lasts at most 12 hours. The port-based UIs (http://kratos:84xx) still use basic-auth,
with the same user and password.

Tokens (read-only, or use headlamp-admin-token to change things):

    kubectl -n platform-ui get secret headlamp-viewer-token -o jsonpath='{.data.token}' | base64 -d

## Start and stop groups

    profctl list                  profiles and their namespaces
    profctl status homelab
    profctl down homelab          stop searxng, postgres, qdrant, neo4j
    profctl up homelab            start them again

A profile is the set of namespaces labelled `profile.kratos/<name>=true`.
GPU consumers and their proxies are not touched by profctl. gpuctl owns the consumers, the proxies must stay up to wake them.

## The GPU

One consumer holds it at a time. The default is `llm` (the shared model gateway).

    export GPUCTL_ADDR=http://10.43.0.50
    gpuctl status
    gpuctl reserve -for 2h       # all consumers stop, the GPU is yours
    gpuctl unreserve             # the default comes back
    gpuctl acquire <name>        # for batch jobs, blocks until ready

`gpuctl` builds from ~/homelab on first use. After a change to the shell env, log in again.
Exit codes: 0 ok, 1 error, 2 refused (busy or reserved).

## Use the LLM

From a pod: http://llm.llm/v1/chat/completions (GPU models) or
http://llm-cpu.llm/v1/embeddings (bge-m3, 1024 dims; small CPU-only models under 10B).
The pod namespace must be labelled `llm.kratos/access=true`.
From your shell: `kubectl -n llm port-forward deploy/llm 18080:8080`.
Models are files in /srv/models, listed in platform/llm/llm.yaml.

Confidential prompts: http://llm-confidential.llm-confidential/v1/chat/completions, for namespaces labelled
`llm-confidential.kratos/access=true`. It serves the models marked `confidential: true` in platform/llm/models and keeps
no request captures or logs (the normal gateways keep recent request bodies in memory). It is its own GPU consumer, so
a call moves the GPU away from llm for a while.

## Change the cluster

Everything is in git: ~/homelab. Edit, commit, push. Flux applies it within
5 minutes, or run `flux reconcile kustomization platform --with-source`.
Do not `kubectl apply` by hand.

## Add your own service (Go)

1. Code in services/<name>/, add the name to `goServices` in flake.nix.
2. `scripts/push <name>` builds the image, pushes it, prints the digest.
3. Manifests in platform/<name>/ (shared) with the image pinned by that digest.
4. GPU consumer: see conventions.md (label, no replicas, Recreate).
5. Commit and push.

## Develop against the cluster

    kubectl -n <ns> port-forward svc/<name> 8080:80
    go run ./services/<name>     # your code, talking to cluster services

## Check before you push

    nix develop -c scripts/check     # same as CI, about a minute
    git config core.hooksPath .githooks   # once, runs it on every push

## Secrets

    sops platform/<dir>/<name>.sops.yaml     # needs ~/.config/sops/age/keys.txt

Never commit a plain secret. Back up the age keys, they cannot be recreated.

## When something is wrong

    kubectl -n <ns> describe pod <pod>
    kubectl -n <ns> logs deploy/<name>
    flux get all -A
    gpuctl status

A reservation or switch that hangs: check for dead pods with the consumer
label, gpuctl ignores finished pods but waits for running ones.

## Add or change an LLM model

One file per model in platform/llm/models/<name>.yaml: `runtime: gpu` or `cpu`,
`ttl`, and the llama-server `cmd`. VRAM/RAM split: `-ngl` and `--n-cpu-moe`.
CPU only: `-ngl 0` (CI rejects a cpu model without it). Then regenerate and commit:

    (cd ~/homelab/services/llmconf && go run . -dir ../../platform/llm)

## Shared services

Each is reached by name once the project namespace has the access label:

    searxng.searxng   (searxng.kratos/access=true)
    postgres.postgres (postgres.kratos/access=true)   new database: scripts/pg-newdb <name>
    qdrant.qdrant     (qdrant.kratos/access=true)
    neo4j.neo4j       (neo4j.kratos/access=true)
    llm.llm, llm-cpu.llm (llm.kratos/access=true)
    llm-confidential.llm-confidential (llm-confidential.kratos/access=true)

## Hackathon app

The pod in `apps/hackathon` runs `app/run.sh` from the repo `~/Documents/hackathon-force` (mounted at the same path),
at `/hackathon/` (also https://kratos.tail2124d4.ts.net:8443/hackathon/). Code in the terminal; a saved file is live
(`uvicorn --reload`). `run.sh` serves on `$PORT` (8000), and requests keep the `/hackathon` prefix (`$ROOT_PATH`), so
use relative URLs in the page. Its env has LLM_URL, EMBED_URL, DATABASE_URL, QDRANT_URL and SEARXNG_URL; datasets are in
the repo's `data/` (`$DATA_DIR`, not in git).

    profctl up hackathon                                    start (or the panel)
    profctl down hackathon                                  stop
    kubectl -n hackathon logs -f deploy/app                 what run.sh prints
    kubectl -n hackathon exec -it deploy/app -- bash        a shell in the pod (uv, npm, the same env)
    kubectl -n hackathon delete pod -l app=hackathon        restart it

The pod's caches and its own venv are in `/srv/hackathon` (`.venv-pod`), so a `.venv` made in the terminal does not
clash with it. Packages with a lock file: `uv sync` in run.sh, `npm ci` for Node.

## Wake on request

Calling `http://llm.llm` or `http://stable-diffusion:1234` takes
the GPU for that consumer by itself (gpuproxy asks gpuctl), then forwards the request.
If you reserved the GPU or another consumer has an active lease, the call returns 503
with `Retry-After: 30` and the reason in the body.

Services without a GPU that sleep when unused (makeup-search, neo4j, Athena speech and pose) have a wake
proxy instead (`services/wakeproxy`): the first call starts them, a browser sees a page that reloads until they are up.

## The panel

`/panel/` (services/panel) has the same operations as `gpuctl` and `profctl`, as buttons.
It keeps no state and has no login of its own: Traefik asks for the sign-in first,
and only Traefik and the Homepage widget may reach the pod (NetworkPolicy).
Changes are POST only and need an `X-Panel` header and a same-host Origin.
"use <consumer>" is `gpuctl acquire` with a 30 minute lease, it returns at once and the
page shows the result. The whole `platform-ui` namespace is labelled `gpu.kratos/access`.

The panel also shows the card (VRAM, temperature, power, load) and the alerts firing now.
Both come from the monitoring stack (docs/monitoring.md); if it is down the panel still works.

## Private chats (Athena)

`http://kratos/athena/#/private` (the lock in the menu): conversations that run on llm-confidential only (no request
logs, no captures), remember nothing, may use only the file tools, the calculator and the clock, keep no text in the
activity log and are deleted, with their files, after 24 hours without activity. Its model picker lists the confidential
models: `qwen4-35b` and `qwen4-35b-abliterated` (refusals removed; served by llm-confidential only, never by llm).
Opening one moves the GPU from llm to llm-confidential, so normal chats wait (503, retried) until the private one idles.
