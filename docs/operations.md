# Operating kith

This guide covers running kith in production: deploying it, the first start,
backups, upgrades, monitoring and troubleshooting. For what each setting does,
see [configuration.md](configuration.md); for the threat model,
[security.md](security.md).

## Deploying

Two maintained examples, both hardened the same way (non-root, read-only root
filesystem, no capabilities, 30 s shutdown grace):

* **Docker Compose:** [`deploy/compose`](../deploy/compose/README.md). One host,
  SQLite by default, optional bundled Postgres.
* **Kubernetes:** [`deploy/kubernetes`](../deploy/kubernetes/README.md). A
  kustomize base with one replica, probes and a persistent volume.

Both expect a homeserver you already run, a Matrix account for the bot, and
secrets supplied as files (`*_FILE` variables), never in `kith.yaml`.

Always pin a release version (`KITH_VERSION=0.1.0`, or the image tag in
`kustomization.yaml`). Don't deploy `latest`: upgrades should be deliberate
(see [Upgrades](#upgrades)).

### One instance, always

kith is a single Matrix device and keeps per-room state in memory. Run exactly
one instance per bot account. Two would answer every message twice and fight
over the device's encryption keys. The Kubernetes example uses `replicas: 1`
with the `Recreate` strategy so a rollout never overlaps two pods; don't add
an autoscaler.

### Shutdown

On SIGTERM kith stops taking new work and waits up to 15 s for in-flight tasks
to post their final reply and write usage and audit records, then closes its
databases. Give it at least 20 s before a hard kill. Both examples use 30 s
(`stop_grace_period` / `terminationGracePeriodSeconds`). Docker's default of
10 s is too short.

## First start

1. **Start kith** with `KITH_MATRIX_PASSWORD` (or a password file). A password
   is needed once, to create the bot's cross-signing keys.
2. **Save the recovery key.** On the first start kith creates cross-signing
   keys, stores them in the account's secret storage, and writes the recovery
   key to `<data_dir>/recovery-key.txt` (mode 0600). It never logs it. You'll
   see the warning `created cross-signing keys; the recovery key was written
   to a file`. Then:
   * copy it into your secret store: `secrets/recovery_key` for Compose, the
     `recovery_key` key of the `kith-secrets` Secret for Kubernetes;
   * enable `KITH_RECOVERY_KEY_FILE` in the deployment and restart;
   * delete `recovery-key.txt` from the data volume.

   With the recovery key set, any new deployment of the same account (a new
   volume, a new cluster) verifies its device on start, and you'll see
   `device cross-signed using the recovery key`.
3. **Verify the bot once** from an admin account in Element: open the bot's
   profile → *Verify*. After that, Element shows kith's messages as coming
   from a verified device, and an impostor device would show up as unverified.
4. **Invite kith to a room** and send `@kith what can you do?`. The answer
   arrives in a thread.

If the account already has cross-signing keys but kith has no recovery key,
it logs `the bot account already has cross-signing keys but no recovery key
was given` and runs with an unverified device. Supply the recovery key, or
reset the account's cross-signing from another client.

## Backups

Back up three things. Without them a restore is partial or impossible.

| What | Where | Why |
|---|---|---|
| The pickle key | your secret store (`pickle_key`) | Encrypts the bot's E2EE keys at rest. **Lose it and the stored keys are unreadable:** the bot needs a fresh device and loses access to encrypted history it held keys for. |
| The recovery key | your secret store (`recovery_key`) | Lets a rebuilt deployment verify its device. |
| The data | SQLite files in `/data`, or the Postgres database | Room memory, settings, budgets, usage, the audit log, schedules and the crypto store. |

### SQLite (default)

kith uses SQLite in WAL mode, and copying the files while it runs can produce
a corrupt backup. The image is distroless, so there's no `sqlite3` to make an
online copy. Stop kith briefly, copy the volume, start it:

```sh
cd deploy/compose
docker compose stop kith
docker run --rm -v kith_kith-data:/data:ro -v "$PWD":/backup:z alpine \
  tar czf /backup/kith-data-$(date +%F).tar.gz -C /data .
docker compose start kith
```

This takes seconds. Messages that arrive meanwhile are delivered when kith
reconnects. (The volume is named `kith_kith-data` because the Compose project
is called `kith`.) On Kubernetes, use volume snapshots taken while the
Deployment is scaled to 0, or the same tar approach from a one-off pod.

To restore, stop kith, extract the archive into an empty volume, start kith.

### Postgres

Use `pg_dump` (or your managed database's backups). kith keeps both of its
stores in that database, so one dump covers everything:

```sh
docker compose exec postgres pg_dump -U kith -Fc kith > kith-$(date +%F).dump
```

## Upgrades

1. Read the [changelog](../CHANGELOG.md) for every version between yours and
   the target. Breaking changes are listed under **Breaking** with upgrade
   steps (see [versioning.md](versioning.md)).
2. **Back up** (above).
3. Change the version: `KITH_VERSION` for Compose, `newTag` in
   `kustomization.yaml` for Kubernetes.
4. Restart: `docker compose up -d`, or `kubectl apply -k` and
   `kubectl rollout status deploy/kith`.
5. Check `/readyz` and the logs.

Database migrations run automatically on start and only move forward. kith
refuses to start on a database whose schema is newer than itself
(`database schema version N is newer than this kith`), so **rolling back means
restoring the backup** taken in step 2, not just starting the old image.

## Sizing

kith is light: it waits on the model API most of the time. As a starting
point, 100m CPU and 128 MiB requested, with a 512 MiB memory limit (the
Kubernetes example's values). Memory grows with the number of active rooms
(about 300 recent messages each are kept in memory) and with concurrent tasks
(`agent.max_concurrent_tasks`, default 8). SQLite is fine for a team's
deployment; choose Postgres if you already operate it or want managed
backups.

## Monitoring

kith serves three endpoints on `http.listen` (`:9090` by default). Keep them
off the public internet; both examples bind or expose them internally only.

* `/healthz`: liveness, the process is up.
* `/readyz`: readiness. Matrix sync is recent and configured MCP servers are
  connected. Returns 503 with the failing checks otherwise.
* `/metrics`: Prometheus metrics (`kith_*`).

Scrape `/metrics` with the job name `kith` and load
[`deploy/prometheus/alerts.yml`](../deploy/prometheus/alerts.yml):

| Alert | Means | First thing to check |
|---|---|---|
| `KithDown` | Prometheus can't scrape kith | Is the container running or crash-looping? Logs. |
| `KithSyncFailing` | Matrix sync keeps failing | Homeserver health, network, the bot's access token. |
| `KithDecryptFailures` | Messages can't be decrypted | See *Unable to decrypt* below. |
| `KithPIIFilterErrors` | The PII filter failed; kith refused requests (fail closed) | The PII sidecar. |
| `KithTasksFailing` | Most tasks end in an error | API key, model outages, tool servers. Logs show the cause. |
| `KithBudgetRefusals` | A daily budget was reached (info) | `!agent usage`; raise the cap if intended. |

There's no metric for "up but not ready". To alert on that, probe `/readyz`
with the Prometheus blackbox exporter.

Logs are JSON on stdout (`log.format: json`). Message content is never
logged.

## Troubleshooting

**`config invalid: read KITH_..._FILE: ... no such file or directory`**: a
secret file is missing or misnamed. **`... permission denied`**: kith (user
65532) can't read it; see `deploy/compose/secrets/README.md`. On SELinux hosts,
keep the `:z` mount options.

**"⚠️ Sorry, the model API rejected my credentials"** in a room: the API key is
wrong or revoked. Fix the secret and restart.

**Sync keeps failing / `KithSyncFailing`**: check that `matrix.homeserver` is
reachable from the container and the homeserver is healthy. If kith exits with
`access token rejected`, the bot was logged out: with a password configured it
logs in again on restart; with `KITH_MATRIX_ACCESS_TOKEN`, issue a new token.

**"Unable to decrypt" / `KithDecryptFailures`**: the bot didn't receive keys
for those messages. Common causes: messages sent before the bot joined (never
decryptable, by design); the bot's device was replaced (new volume without the
recovery key, or a lost pickle key), so senders must re-share keys, which
Element does for new messages; a user's client is set to share keys only with
verified devices, so verify the bot.

**The bot ignores invites**: check `matrix.invite_policy`. `same_server`
accepts only users on the bot's homeserver.

**`address already in use` on 9090**: another process holds the port; change
the published port in `docker-compose.yml`.

**`read-only file system`** in the logs: kith wrote outside `/data`. That's a
bug; please report it with the log line.

## Verifying releases

Every release is built by the `release` workflow from a tag, and signed with
[cosign](https://docs.sigstore.dev/) "keyless": the signature is tied to that
workflow's GitHub identity, not to a key someone could leak. Images also carry
an SBOM and SLSA build provenance. You need `cosign` v2.4 or later (bundle
support).

Set these once (replace the version):

```sh
VERSION=0.1.0
IDENTITY='^https://github.com/Edu963/kith/\.github/workflows/release\.yml@refs/tags/v'
ISSUER=https://token.actions.githubusercontent.com
```

**Container image**: checks the signature on the image digest:

```sh
cosign verify "ghcr.io/edu963/kith:${VERSION}" \
  --certificate-identity-regexp "$IDENTITY" --certificate-oidc-issuer "$ISSUER"
```

**Binaries**: download the archive, `checksums.txt` and
`checksums.txt.sigstore.json` (the signature bundle) from the release, then:

```sh
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp "$IDENTITY" --certificate-oidc-issuer "$ISSUER"
sha256sum --ignore-missing -c checksums.txt
```

**SBOM and provenance** of the image:

```sh
docker buildx imagetools inspect "ghcr.io/edu963/kith:${VERSION}" --format '{{ json .SBOM }}'
docker buildx imagetools inspect "ghcr.io/edu963/kith:${VERSION}" --format '{{ json .Provenance }}'
```

Each binary archive also has an SPDX SBOM (`*.sbom.json`) attached to the
release.

To pin exactly what you verified, deploy by digest
(`ghcr.io/edu963/kith@sha256:...`, shown by `cosign verify`) instead of by tag.
