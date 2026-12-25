# Production Readiness and Open-Source Polish Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give kith a documented production path, a verifiable release pipeline, automated supply-chain checks and standard OSS hygiene, then prove it with a release candidate.

**Architecture:** Everything is repository files: deployment examples under `deploy/`, docs under `docs/`, GitHub config under `.github/`. Validation runs through Makefile targets that use pinned tool containers, so local checks and CI run the same commands. No Go code changes.

**Tech Stack:** Docker Compose, Kubernetes + kustomize, Prometheus rules, GitHub Actions, GoReleaser v2, cosign keyless, Dependabot, CodeQL, OpenSSF Scorecard.

**Spec:** `docs/superpowers/specs/2026-12-25-production-readiness-design.md`

## Global Constraints

- No changes to config keys, env vars, CLI, chat commands, metrics, HTTP endpoints or data layout. `make dev-up` and `make run` keep working.
- Secrets never in YAML: env vars or `*_FILE` files only (`KITH_MATRIX_PASSWORD`, `KITH_PICKLE_KEY`, `KITH_RECOVERY_KEY`, `ANTHROPIC_API_KEY`, `KITH_OPENAI_API_KEY`, `KITH_POSTGRES_DSN`, `KITH_PII_TOKEN`).
- Exactly one kith instance: Compose runs one container; Kubernetes `replicas: 1`, `strategy: Recreate`.
- Shutdown grace 30 s everywhere (`stop_grace_period: 30s`, `terminationGracePeriodSeconds: 30`); kith drains for 15 s.
- Containers: non-root, read-only root filesystem, no new privileges, all capabilities dropped, seccomp RuntimeDefault (Kubernetes).
- Image reference lowercase: `ghcr.io/edu963/kith`; examples pin an explicit version (`0.1.0-rc.1` placeholder, documented), never `latest`.
- Nothing is published (tags, packages, GitHub settings) without the owner's explicit approval at that moment. Pushing commits to `main` is covered by the approved design.
- Third-party actions pinned to full commit SHAs with `# vX.Y.Z` comments; workflow `permissions` default `contents: read`, elevated per job only.

## Review Focus

1. **Postgres profile in Compose**: kith must not start before Postgres is healthy, and the DSN comes from a secret file. Pinned by Task 1 Step 5 (`docker compose --profile postgres config` shows `depends_on: condition: service_healthy` and the `KITH_POSTGRES_DSN_FILE` mapping).
2. **Missing secret file**: an operator who forgets a secret file should get a clear Compose error, not a half-started bot. Pinned by Task 1 Step 6.
3. **Read-only root filesystem**: anything kith writes outside `/data` breaks at runtime only. Pinned by Task 1 Step 7 (real run against the dev Synapse until `/readyz` is 200).
4. **Pre-release image tags**: an `-rc` tag must not move `latest` or `0.1`. Pinned by Task 5 Step 2 (metadata-action config with `latest=auto` and semver patterns, checked against the docs rule) and verified in Task 7.
5. **Signing by digest**: cosign must sign the pushed digest, not a mutable tag, or verification can be bypassed by re-tagging. Pinned by Task 5 Step 3 (`cosign sign` uses `${{ steps.build.outputs.digest }}`) and verified in Task 7.

---

### Task 1: Production Docker Compose example

**Files:**
- Create: `deploy/compose/docker-compose.yml`, `deploy/compose/kith.yaml`, `deploy/compose/secrets/README.md`, `deploy/compose/README.md`
- Create (test only, scratch dir, not committed): `docker-compose.test.yml` override
- Modify: `.gitignore` (ignore `deploy/compose/secrets/*` except `README.md`)

**Interfaces:**
- Produces: secret file names used by Tasks 2 and 3 docs: `matrix_password`, `pickle_key`, `anthropic_api_key`, optional `recovery_key`, `postgres_dsn`, `postgres_password`. Mounted at `/run/secrets/<name>`, wired via `KITH_<NAME>_FILE` (`KITH_MATRIX_PASSWORD_FILE`, `KITH_PICKLE_KEY_FILE`, `ANTHROPIC_API_KEY_FILE`, `KITH_RECOVERY_KEY_FILE`, `KITH_POSTGRES_DSN_FILE`).
- Produces: `deploy/compose/kith.yaml`, reused verbatim as the Kubernetes ConfigMap source in Task 2.

- [ ] **Step 1: Confirm `*_FILE` support and the env name for the API key** — `grep -n '_FILE' internal/config/*.go`; expected: a generic `NAME_FILE` lookup covering every secret above. If `ANTHROPIC_API_KEY_FILE` is not supported, use what the code supports and note it.
- [ ] **Step 2: Write `deploy/compose/kith.yaml`** — copy the structure of `examples/kith.yaml`; set `log.format: json`, `data_dir: /data`, `http.listen: ":9090"`, `matrix.invite_policy: same_server`, `e2ee.enabled: true`, budgets `global.daily_usd: 20`, `room_default.daily_usd: 5`, placeholder homeserver/user/admins (`example.org`) with "change me" comments.
- [ ] **Step 3: Write `deploy/compose/docker-compose.yml`** — service `kith`: `image: ghcr.io/edu963/kith:${KITH_VERSION:?set KITH_VERSION}`, config mounted read-only at `/etc/kith/kith.yaml`, volume `kith-data:/data`, `secrets:` as in Interfaces, `stop_grace_period: 30s`, `read_only: true`, `security_opt: [no-new-privileges:true]`, `cap_drop: [ALL]`, `restart: unless-stopped`, port `127.0.0.1:9090:9090`. Service `postgres` under `profiles: [postgres]` (`postgres:17-alpine`, `POSTGRES_PASSWORD_FILE`, healthcheck `pg_isready`, volume). kith `depends_on: postgres: {condition: service_healthy, required: false}`.
- [ ] **Step 4: Write `secrets/README.md` and `deploy/compose/README.md`** — how to create each secret file (`openssl rand -hex 32 > secrets/pickle_key`, `chmod 600`), set `KITH_VERSION`, start, enable the postgres profile and set `storage.driver: postgres`.
- [ ] **Step 5: Validate both profiles** — Run: `cd deploy/compose && KITH_VERSION=0.0.0 docker compose config -q && KITH_VERSION=0.0.0 docker compose --profile postgres config | grep -A2 'condition: service_healthy'`. Expected: exit 0 and the healthy condition printed.
- [ ] **Step 6: Missing secret fails clearly** — with `secrets/` empty, Run: `KITH_VERSION=0.0.0 docker compose up --no-start 2>&1 | head -3`. Expected: an error naming the missing secret file. Note the exact message in `secrets/README.md` troubleshooting.
- [ ] **Step 7: Real read-only run** — in the scratch dir, an override file: `image: kith:dev` (build with `make image`), homeserver `http://synapse:8008`, `user_id: "@kith:localhost"`, joins the external network `kith-dev_default`; secret files with the dev values (`kith-dev-password`, a random pickle key, dummy API key). Run it, then `curl -fsS http://127.0.0.1:9090/readyz`. Expected: `{"status":"ready"...}` within 60 s and no "read-only file system" in `docker compose logs kith`. If a scratch dir is needed, add `tmpfs` for it in the real file. Then `docker compose down -v`. Note: this logs in as the dev `@kith` user with a new device; use a fresh data volume and remove it afterwards.
- [ ] **Step 8: Commit** — `git add deploy/compose .gitignore && git commit -m "deploy: production Docker Compose example"`

### Task 2: Kubernetes manifests, alert rules and `make check-deploy`

**Files:**
- Create: `deploy/kubernetes/{kustomization.yaml,deployment.yaml,pvc.yaml,service.yaml,secret.example.yaml,README.md}`
- Create: `deploy/prometheus/alerts.yml`
- Modify: `Makefile` (target `check-deploy`), `.github/workflows/ci.yml` (job `deploy` running `make check-deploy`)

**Interfaces:**
- Consumes: `deploy/compose/kith.yaml` (Task 1) via kustomize `configMapGenerator` (`files: [kith.yaml=../compose/kith.yaml]`; if kustomize's load restrictor refuses the parent path, copy the file into `deploy/kubernetes/` and add a `check-deploy` diff that keeps the two identical).
- Produces: `make check-deploy` (used by CI and Task 5), alert names `KithDown`, `KithNotReady`, `KithSyncFailing`, `KithDecryptFailures`, `KithPIIFilterErrors`, `KithBudgetRefusals` (referenced by Task 3 docs).

- [ ] **Step 1: Look up exact metric names** — `grep -rn 'Name: *"kith_' internal/observability/`; use those names verbatim in the rules.
- [ ] **Step 2: Write the manifests** — Deployment: `replicas: 1`, `strategy: {type: Recreate}`, image `ghcr.io/edu963/kith:0.1.0-rc.1`, args `["run"]`, env `KITH_*_FILE=/run/secrets/kith/<key>`, secret volume from Secret `kith-secrets`, PVC `kith-data` at `/data`, ConfigMap at `/etc/kith`, probes: liveness `GET /healthz`, readiness `GET /readyz`, startupProbe `/healthz` with `failureThreshold: 30, periodSeconds: 5`; `terminationGracePeriodSeconds: 30`; pod `securityContext: {runAsNonRoot: true, runAsUser: 65532, fsGroup: 65532, seccompProfile: {type: RuntimeDefault}}`; container `{readOnlyRootFilesystem: true, allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}`; resources requests `100m/128Mi`, limits `memory: 512Mi`. PVC `ReadWriteOnce` `1Gi`. Service ClusterIP port `9090` named `metrics`. `secret.example.yaml` is NOT in `kustomization.yaml` resources; README says to create the Secret with `kubectl create secret generic kith-secrets --from-file=...`.
- [ ] **Step 3: Write `deploy/prometheus/alerts.yml`** — group `kith`; `KithDown: up{job="kith"} == 0 for 5m`; `KithNotReady` on the readiness/sync metric `for 10m`; `KithSyncFailing: increase(kith_sync_failures_total[15m]) > 3`; `KithDecryptFailures: increase(kith_decrypt_failures_total[30m]) > 10`; `KithPIIFilterErrors: increase(kith_pii_filter_errors_total[10m]) > 0`; `KithBudgetRefusals: increase(kith_budget_refusals_total[1h]) > 0` severity `info`. Each with `summary` and `description` annotations.
- [ ] **Step 4: Add `check-deploy` to the Makefile** — runs, with pinned images: `kustomize build deploy/kubernetes | kubeconform -strict -summary -kubernetes-version 1.31.0` (`registry.k8s.io/kustomize/kustomize:v5.*`, `ghcr.io/yannh/kubeconform:v0.6.*`); `promtool check rules deploy/prometheus/alerts.yml` (`prom/prometheus:v3.*`, `--entrypoint promtool`); `docker compose -f deploy/compose/docker-compose.yml config -q` with `KITH_VERSION=0.0.0`. Pin exact image tags.
- [ ] **Step 5: Run it** — Run: `make check-deploy`. Expected: kubeconform `Summary: N resources found ... Valid: N, Invalid: 0, Errors: 0`, promtool `SUCCESS: 6 rules found`, compose exit 0.
- [ ] **Step 6: Break it once** — temporarily set `replicas: "one"` in deployment.yaml, run `make check-deploy`, expect a kubeconform failure, revert.
- [ ] **Step 7: CI job** — add job `deploy` to `ci.yml` running `make check-deploy` on `ubuntu-latest`.
- [ ] **Step 8: Commit** — `git commit -m "deploy: Kubernetes manifests, Prometheus alert rules, make check-deploy"`

### Task 3: Operations guide and README section

**Files:**
- Create: `docs/operations.md`
- Modify: `README.md` (new "Running in production" section after Quick start), `docs/security.md` (operator checklist links to operations.md)

**Interfaces:**
- Consumes: secret names (Task 1), alert names (Task 2).
- Produces: anchor `docs/operations.md#verifying-releases` (filled in by Task 5).

- [ ] **Step 1: Write `docs/operations.md`** with sections, in order: Deploying (Compose, Kubernetes, links); First start and the recovery key (move it to the secret store as `recovery_key`, delete `recovery-key.txt`); Verify the bot's device; Single instance; Shutdown and the 30 s grace; Backups (SQLite: stop, copy volume, start, with the exact `docker run --rm -v kith-data:/data -v $PWD:/backup alpine tar czf ...` command; Postgres: `pg_dump`; always back up `pickle_key` and the recovery key; losing the pickle key makes stored E2EE keys unreadable); Upgrades (read CHANGELOG, back up, bump `KITH_VERSION`/image tag, restart; migrations run on start; kith refuses a newer schema; rollback = restore backup); Sizing; Monitoring (scrape `:9090/metrics`, load `deploy/prometheus/alerts.yml`, what each alert means); Troubleshooting (sync failing, "unable to decrypt", "API rejected my credentials", port in use, read-only filesystem errors); Verifying releases (placeholder heading, filled in Task 5).
- [ ] **Step 2: README section** — 5–8 lines: one instance, use `deploy/compose` or `deploy/kubernetes`, read `docs/operations.md`, pin a version.
- [ ] **Step 3: Check links** — Run: `grep -o '](docs/[^)#]*\|](\.\./[^)#]*\|](deploy/[^)#]*' -r README.md docs/*.md | sed 's/.*](//' | sort -u` and confirm each path exists (resolve `../` relative to `docs/`). Expected: no missing paths.
- [ ] **Step 4: Commit** — `git commit -m "docs: operations guide (deploy, backups, upgrades, monitoring)"`

### Task 4: CI hardening and supply-chain scanning

**Files:**
- Modify: `.github/workflows/ci.yml` (job `vuln`, top-level `permissions: contents: read`, SHA pins), `.github/workflows/release.yml` (SHA pins)
- Create: `.github/workflows/codeql.yml`, `.github/workflows/scorecard.yml`, `.github/dependabot.yml`
- Modify: `Makefile` (target `check-workflows`: `rhysd/actionlint:1.7.*` pinned image over `.github/workflows/`), add `check-workflows` to the `deploy` CI job
- Modify: `README.md` (Scorecard badge)

**Interfaces:**
- Produces: `make check-workflows`; workflow files pinned by SHA (Task 5 edits `release.yml` and keeps the pin style).

- [ ] **Step 1: `vuln` job** — `ubuntu-latest`, checkout, setup-go, `go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 -tags goolm ./...` (pin the version current at implementation time). Run the same locally first: `~/go/bin/govulncheck -tags goolm ./...`. Expected: `No vulnerabilities found.` If findings: fix by bumping the dependency in its own commit before continuing; report any that can't be fixed.
- [ ] **Step 2: `codeql.yml`** — on push to main, PR, weekly cron; `permissions: {security-events: write, contents: read}`; `github/codeql-action/init` with `languages: go`, `build-mode: autobuild` (or manual `go build -tags goolm ./...`), then `analyze`.
- [ ] **Step 3: `scorecard.yml`** — `ossf/scorecard-action` on push to main + weekly; `permissions: {security-events: write, id-token: write, contents: read}`; `publish_results: true`; upload SARIF via codeql-action `upload-sarif`. README badge `https://api.scorecard.dev/projects/github.com/Edu963/kith/badge`.
- [ ] **Step 4: `dependabot.yml`** — `version: 2`; ecosystems `gomod` (`/`), `github-actions` (`/`), `docker` (`/` for the Dockerfile); `schedule.interval: weekly`; groups: gomod `minor-and-patch` (`update-types: [minor, patch]`), actions `all`. `commit-message.prefix: deps`.
- [ ] **Step 5: Pin every action by SHA** — for each `uses: owner/repo@vN`, resolve with `gh api repos/<owner>/<repo>/git/ref/tags/<latest vN.x.y> --jq .object.sha` (dereference annotated tags via `git/tags/<sha>` when `.object.type == "tag"`), write `uses: owner/repo@<40-char sha> # vN.x.y`. Run: `grep -nE 'uses: [^ ]+@[^ ]+' .github/workflows/*.yml | grep -vE '@[0-9a-f]{40} # v'`. Expected: no output.
- [ ] **Step 6: Minimal permissions** — top-level `permissions: contents: read` in every workflow; elevated only in the jobs that need it (release jobs keep `contents: write`, `packages: write`, plus `id-token: write` in Task 5).
- [ ] **Step 7: `check-workflows`** — Run: `make check-workflows`. Expected: no output, exit 0.
- [ ] **Step 8: Commit** — `git commit -m "ci: govulncheck, CodeQL, Scorecard, Dependabot; pin actions by SHA"`

### Task 5: Signed, attested releases

**Files:**
- Modify: `.goreleaser.yaml`, `.github/workflows/release.yml`, `docs/operations.md` (Verifying releases), `Makefile` (target `check-release`: `goreleaser check` via pinned `goreleaser/goreleaser:v2.*` image)

**Interfaces:**
- Consumes: SHA-pin style and permissions from Task 4; anchor from Task 3.

- [ ] **Step 1: GoReleaser** — add `sboms: [{artifacts: archive}]`; `signs: [{cmd: cosign, certificate: "${artifact}.pem", signature: "${artifact}.sig", args: ["sign-blob", "--yes", "--output-certificate=${certificate}", "--output-signature=${signature}", "${artifact}"], artifacts: checksum}]`; `release.prerelease: auto`. Run: `make check-release`. Expected: `config is valid`.
- [ ] **Step 2: Image tags** — metadata-action: `flavor: latest=auto`; tags `type=semver,pattern={{version}}`, `type=semver,pattern={{major}}.{{minor}}`. Confirm in the metadata-action README that `{{major}}.{{minor}}` and `latest` are skipped for pre-release versions; if not, add `enable=${{ !contains(github.ref_name, '-') }}` to those entries.
- [ ] **Step 3: Release workflow** — verify job installs `sigstore/cosign-installer` and `anchore/sbom-action/download-syft` before GoReleaser, with `id-token: write`. Image job: `id: build` on build-push-action with `provenance: mode=max`, `sbom: true`; then `cosign sign --yes ghcr.io/edu963/kith@${{ steps.build.outputs.digest }}`; job `permissions: {contents: read, packages: write, id-token: write, attestations: write}`. Image name lowercase literal `ghcr.io/edu963/kith`.
- [ ] **Step 4: Verifying releases docs** — exact commands: `cosign verify ghcr.io/edu963/kith:<version> --certificate-identity-regexp '^https://github.com/Edu963/kith/.github/workflows/release.yml@refs/tags/v' --certificate-oidc-issuer https://token.actions.githubusercontent.com`; `cosign verify-blob --certificate checksums.txt.pem --signature checksums.txt.sig --certificate-identity-regexp ... --certificate-oidc-issuer ... checksums.txt`; then `sha256sum -c checksums.txt --ignore-missing`; `docker buildx imagetools inspect ghcr.io/edu963/kith:<version> --format '{{json .SBOM}}'`.
- [ ] **Step 5: Validate** — Run: `make check-release check-workflows`. Expected: both pass.
- [ ] **Step 6: Commit** — `git commit -m "release: SBOMs, cosign keyless signatures, build provenance"`

### Task 6: Project hygiene

**Files:**
- Create: `.github/ISSUE_TEMPLATE/bug_report.yml`, `.github/ISSUE_TEMPLATE/feature_request.yml`, `.github/ISSUE_TEMPLATE/config.yml`, `.github/PULL_REQUEST_TEMPLATE.md`, `.github/CODEOWNERS`, `CHANGELOG.md`, `docs/versioning.md`
- Move: `PLAN.md` → `docs/development/plan.md`, `PROGRESS.md` → `docs/development/progress.md`
- Modify: `CONTRIBUTING.md` (link versioning + changelog rule), `README.md` (docs list, if it lists files), any file linking the moved notes

- [ ] **Step 1: Issue forms** — bug: fields `version` (required, "output of `kith version`"), `deployment` (dropdown: Docker Compose, Kubernetes, binary, other), `provider` (dropdown: anthropic, openai-compatible), `what happened`, `expected`, `logs` (render: shell, "redact secrets"), checkbox "not a security issue (use private reporting)". Feature: problem, proposal, alternatives. `config.yml`: `blank_issues_enabled: false`, contact link "Report a vulnerability" → `https://github.com/Edu963/kith/security/advisories/new`.
- [ ] **Step 2: PR template and CODEOWNERS** — PR checklist: tests added, `make lint test` green, CHANGELOG "Unreleased" updated for user-visible changes, docs updated, no secrets. CODEOWNERS: `* @Edu963`.
- [ ] **Step 3: `CHANGELOG.md`** — Keep a Changelog 1.1.0 + SemVer header; `## [Unreleased]` (Compose/Kubernetes examples, operations guide, signed releases, CI scanning); `## [0.1.0] - unreleased` summarising today's features from README Features and `docs/development/progress.md` (M0–M10) plus the review hardening (crash fixes, fail-closed room config, graceful shutdown). On tagging, Unreleased folds into 0.1.0.
- [ ] **Step 4: `docs/versioning.md`** — SemVer; public surface list (config keys, env vars incl. `*_FILE`, CLI, chat commands, metrics names/labels, HTTP endpoints, data and migrations); pre-1.0 rule (breaking changes allowed in minor versions, always under a "Breaking" heading in the changelog with upgrade steps); migrations forward-only; supported versions = SECURITY.md.
- [ ] **Step 5: Move internal notes** — `git mv PLAN.md docs/development/plan.md && git mv PROGRESS.md docs/development/progress.md`; then `grep -rn 'PLAN.md\|PROGRESS.md' --exclude-dir=.git .` and fix every hit. Expected after fixes: no hits outside `docs/development/` and `docs/superpowers/`.
- [ ] **Step 6: Validate** — `make check-workflows` (issue forms aren't checked by actionlint; validate YAML parse with `python3 -c 'import yaml,glob; [yaml.safe_load(open(f)) for f in glob.glob(".github/**/*.yml", recursive=True)]'`). Expected: no errors.
- [ ] **Step 7: Commit** — `git commit -m "repo: issue/PR templates, CODEOWNERS, changelog, versioning policy; move dev notes"`

### Task 7: Land, then release candidate (owner gates)

- [ ] **Step 1: Full local check** — Run: `make lint test check-deploy check-workflows check-release`. Expected: all pass.
- [ ] **Step 2: Push to main and watch CI** — `git push origin main`; `gh run watch <id> --exit-status` for CI, CodeQL and Scorecard. Expected: all green. Fix forward if not.
- [ ] **Step 3: OWNER GATE: tag `v0.1.0-rc.1`** — ask the owner first. Then `git tag -a v0.1.0-rc.1 -m "v0.1.0-rc.1" && git push origin v0.1.0-rc.1`, watch the release workflow.
- [ ] **Step 4: Verify the rc** — draft pre-release has 4 archives, `checksums.txt` + `.sig` + `.pem`, SBOMs; GHCR has only tag `0.1.0-rc.1` (no `latest`, no `0.1`); run every command from `docs/operations.md#verifying-releases`. Expected: all verify.
- [ ] **Step 5: OWNER GATES: GitHub settings**, each proposed separately: make the GHCR package public; branch protection on `main` (required checks: lint, test, integration, image, deploy, vuln; no force pushes; no deletions); Dependabot alerts + security updates; optionally Discussions.
- [ ] **Step 6: Compose smoke test with the published image** — after the package is public: Task 1 Step 7 again with `image: ghcr.io/edu963/kith:0.1.0-rc.1`. Expected: `/readyz` ready.
