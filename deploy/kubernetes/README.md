# kith on Kubernetes

A kustomize base for one kith instance. Bring your own Matrix homeserver (and
Postgres, if you use it).

```sh
kubectl create namespace kith

# Secrets, from files you create locally (see deploy/compose/secrets/README.md
# for what each one is). Or use your secret manager; the Secret must be named
# kith-secrets and have these keys.
kubectl -n kith create secret generic kith-secrets \
  --from-file=matrix_password --from-file=pickle_key --from-file=anthropic_api_key

# Edit kith.yaml (homeserver, bot user, admins, budgets) and the image tag in
# kustomization.yaml, then:
kubectl apply -n kith -k deploy/kubernetes
kubectl -n kith rollout status deploy/kith
```

What's in it:

* **One replica, `Recreate` strategy.** kith is one Matrix device; two pods
  would double-answer and fight over encryption keys. Never scale it up.
* **30 s termination grace**, so in-flight replies and audit records are
  written before shutdown.
* **Restricted security context:** non-root (65532), read-only root
  filesystem, no privilege escalation, all capabilities dropped, seccomp
  `RuntimeDefault`, no service account token.
* **Probes:** startup and liveness on `/healthz`, readiness on `/readyz`
  (Matrix sync healthy and MCP servers connected).
* **Storage:** a 1 Gi `ReadWriteOnce` volume at `/data` (SQLite files and the
  generated recovery key). With Postgres it holds only the recovery key file.
* **Service** `kith:9090` exposes `/metrics` for Prometheus. Alert rules are in
  [`deploy/prometheus/alerts.yml`](../prometheus/alerts.yml).

`kith.yaml` here is kept identical to `deploy/compose/kith.yaml`
(`make check-deploy` fails if they drift). After the first start, add
`recovery_key` to the Secret and uncomment `KITH_RECOVERY_KEY_FILE`. See
[docs/operations.md](../../docs/operations.md).
