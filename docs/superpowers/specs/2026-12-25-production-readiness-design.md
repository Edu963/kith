# Production readiness and open-source polish: design

Date: 2026-12-25. Status: approved approach, design written for planning.

## Intent

kith works and is well tested, but nobody outside the author can yet run it in
production with confidence, and the repository doesn't yet show the signals
people look for before adopting or contributing to a project. The goal is to
close that gap: a real, verifiable release; a documented, safe path to
production; a trustworthy supply chain; and the usual hygiene of a maintained
open-source project.

The owner delegated the decisions ("I trust your decision making"). Everything
below marked *call* is a decision made on that basis.

## Goals

1. An operator can go from zero to a production deployment using only the
   repository: Docker Compose or Kubernetes, with backups, upgrades, the
   recovery key and monitoring covered.
2. Every release is reproducible and verifiable: signed images, SBOMs,
   build provenance, checksums.
3. Dependencies and CI actions are scanned and kept current automatically.
4. Contributors find templates, ownership, a changelog and a versioning policy.
5. A first release candidate proves the release pipeline end to end.

## Non-goals

* New bot features or behaviour changes. The one exception is anything a
  deployment artifact strictly needs (none expected).
* A Helm chart (*call*: a chart is a large ongoing maintenance surface for a
  one-maintainer project; plain manifests with kustomize cover the need and
  are easy to template later).
* A documentation website. The Markdown docs in `docs/` stay the docs.
* Windows builds.
* High availability. kith is a single Matrix device with in-memory state; it
  must run as exactly one instance (see Constraints).

## Anti-goals (would make this a failure even if it "works")

* Breaking existing config keys, environment variables, commands, metrics or
  the data layout. Existing dev workflows (`make dev-up`, `make run`) keep
  working.
* Examples that are insecure by default (secrets in YAML, root containers,
  open invite policy) or that silently lose data (shutdown killed before the
  drain, no backup guidance for the pickle key).
* Publishing anything (tags, images, GitHub settings) without the owner's
  explicit go-ahead at that moment.
* CI that becomes flaky or slow enough to ignore.

## Constraints and facts the design relies on

* **One instance only.** Two kith processes with the same account and device
  would fight over the E2EE device and double-answer. Kubernetes uses
  `replicas: 1` with `strategy: Recreate`; Compose runs one container.
* **Shutdown.** kith drains in-flight handlers for up to 15 s on SIGTERM.
  Docker's default stop timeout is 10 s, Kubernetes' is 30 s. Examples set
  30 s (`stop_grace_period`, `terminationGracePeriodSeconds`).
* **Secrets** are never read from YAML; they come from env vars or `*_FILE`
  files (`KITH_MATRIX_PASSWORD`, `KITH_PICKLE_KEY`, `KITH_RECOVERY_KEY`,
  `ANTHROPIC_API_KEY`, `KITH_OPENAI_API_KEY`, `KITH_POSTGRES_DSN`,
  `KITH_PII_TOKEN`). Examples use Docker/Kubernetes secrets mounted as files.
* **State.** `data_dir` holds `kith.db`, `matrix.db` (SQLite mode) and the
  generated `recovery-key.txt`. With Postgres, both stores live in Postgres.
  Losing `KITH_PICKLE_KEY` makes the stored E2EE keys unreadable; losing the
  recovery key prevents a new deployment from verifying itself.
* **Migrations** run automatically on start, are forward-only, and kith
  refuses to start on a schema newer than itself. So: back up before
  upgrading; rollback means restoring the backup.
* **Image** is distroless `static-debian12:nonroot`, port 9090 serves
  `/healthz`, `/readyz`, `/metrics`; `kith healthcheck` exists for container
  healthchecks.
* The repo is public on GitHub; private vulnerability reporting is enabled;
  `main` is not protected; no tags exist.

## Approaches considered

1. **Workstreams in dependency order (picked).** Production path, then supply
   chain, then hygiene, then the release candidate. Each lands as its own
   commit(s) with CI green; the release candidate comes last so it exercises
   everything before it.
2. **Release first, polish after.** Cut `v0.1.0` now and iterate. Faster to a
   tag, but the first release would ship without signing, SBOMs or deployment
   docs, and the first impression is the one that sticks.
3. **Adopt a template wholesale** (a "Go OSS starter" repository). Quick, but
   it drags in conventions that don't fit (Helm, docs site, release bots) and
   overwrites files that are already good.

Approach 1 was laid out to the owner and approved.

## Design

### A. Production path

* `deploy/compose/`:
  * `docker-compose.yml`: kith from `ghcr.io/edu963/kith:<version>`, optional
    Postgres behind a profile, named volume for `/data`, secrets as Docker
    secrets (files), `stop_grace_period: 30s`, `read_only: true` root
    filesystem, `no-new-privileges`, restart policy, healthcheck via the image.
    No Synapse (operators bring their homeserver).
  * `kith.yaml`: production-leaning config (json logs, `same_server` invite
    policy, budgets set, E2EE on).
  * `.env.example` / `secrets/README.md` explaining which secret files to
    create. Real secret files are git-ignored.
* `deploy/kubernetes/`: kustomize base with Namespace-free resources
  (Deployment `replicas: 1` + `Recreate`, PVC, ConfigMap from `kith.yaml`,
  Secret example with placeholder values and a clear "replace me", Service
  for the metrics port, liveness `/healthz`, readiness `/readyz`, startup
  probe, `terminationGracePeriodSeconds: 30`, restricted securityContext:
  non-root, read-only root fs, drop all capabilities, seccomp RuntimeDefault),
  plus `kustomization.yaml`. Validated in CI with `kubectl kustomize` (or
  kubeconform) so they can't rot.
* `deploy/prometheus/alerts.yml`: alert rules on the metrics the security
  checklist already names (budget refusals, PII filter errors, decrypt
  failures, sync failures) plus `up == 0` and readiness.
* `docs/operations.md`: deploying (links to both examples), first start and
  the recovery key (move to secret store, delete the file), verifying the bot
  device, backups (what to back up for SQLite vs Postgres, plus the pickle key
  and recovery key), upgrades (read the
  changelog, back up, pull, restart; migrations run automatically;
  rollback = restore), single-instance rule, shutdown grace, sizing guidance,
  monitoring and the alert rules, troubleshooting common failures (sync,
  "unable to decrypt", API key rejected, port conflicts).
* **SQLite backups** (*call*): the image is distroless (no `sqlite3`), and
  copying WAL-mode files from a running process is unsafe. Document
  stop → copy the volume → start (seconds of downtime; queued messages are
  picked up on restart), or a filesystem/volume snapshot taken while stopped.
  Postgres deployments use `pg_dump`. A `kith backup` command would be a new
  feature and is out of scope here.
* **Read-only root filesystem**: the builder confirms kith writes only to
  `/data` by running the Compose example with `read_only: true`; if something
  needs a scratch dir, add a `tmpfs` for it rather than dropping the setting.
* README gets a short "Running in production" section pointing at the above.

### B. Supply chain

* CI additions: `govulncheck` job; CodeQL workflow for Go; OpenSSF Scorecard
  workflow (weekly + on main) publishing a badge; kubernetes manifest
  validation (from A).
* `.github/dependabot.yml`: gomod, github-actions and docker ecosystems,
  weekly, grouped minor/patch updates to keep PR noise low.
* All third-party actions pinned to full commit SHAs with the version as a
  trailing comment (Dependabot keeps them current). Workflow-level
  `permissions` minimal, elevated per job only where needed.
* Release workflow: GoReleaser generates SBOMs for archives; checksums signed
  with cosign keyless (GitHub OIDC); the container image is built with SBOM
  and provenance attestations and signed with cosign keyless. Verification
  instructions go in `docs/operations.md` (or `SECURITY.md`).

### C. Project hygiene

* `.github/ISSUE_TEMPLATE/` (bug report and feature request as issue forms,
  `config.yml` routing security reports to private reporting and questions
  to Discussions if enabled), `.github/PULL_REQUEST_TEMPLATE.md`,
  `.github/CODEOWNERS` (`* @Edu963`).
* `CHANGELOG.md` in Keep a Changelog format, starting with `0.1.0` describing
  what exists today (milestones M0–M10 and the review fixes).
* `docs/versioning.md` (or a section in CONTRIBUTING): SemVer; what counts as
  the public surface (config keys, env vars, CLI, chat commands, metrics,
  HTTP endpoints, data/migrations); pre-1.0 policy (minor may break, always
  noted in the changelog); supported versions match SECURITY.md.
* Move `PLAN.md` and `PROGRESS.md` to `docs/development/` (history of how kith
  was built) and fix any links.
* Release notes: GoReleaser keeps generating the draft notes; the maintainer
  pastes the CHANGELOG section when publishing (the release is a draft by
  design).

### D. First release candidate

* Once A–C are on `main` and CI is green, tag `v0.1.0-rc.1` (owner approval
  required at that moment). Verify: draft GitHub release with archives,
  checksums, SBOMs and signatures; multi-arch image on GHCR with attestations;
  `cosign verify` succeeds; the Compose example starts with the published
  image.
* **GHCR visibility**: GitHub creates a new container package as *private*
  on first push. For anyone else to pull the image, the owner must set the
  package to public after the rc push (a one-time setting; proposed to the
  owner, not done silently). Image references are lowercase
  (`ghcr.io/edu963/kith`), as GHCR requires.
* GoReleaser marks `-rc` tags as pre-releases (`prerelease: auto`), and the
  image gets only the exact version tag (no `latest`, no `0.1`) for
  pre-releases; examples pin an explicit version.
* GitHub settings, each proposed separately for the owner's approval: branch
  protection on `main` (require CI checks, no force pushes), Dependabot
  security alerts and updates, optionally Discussions.

## Left to the builder

* Exact file layout inside `deploy/`, the specific alert thresholds, and the
  wording of docs and templates.
* Whether manifest validation uses `kubectl kustomize` + kubeconform or
  another lightweight validator.
* SHA pinning mechanics (manual lookup or a tool), as long as each pin carries
  its version comment.
* Whether Scorecard results are uploaded to code scanning.
