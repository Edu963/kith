# Versioning and releases

kith follows [Semantic Versioning](https://semver.org/). Every release is
listed in the [changelog](../CHANGELOG.md).

## What counts as the public interface

A change to any of these is a breaking change:

* **Configuration**: keys in `kith.yaml`, their meaning and defaults.
* **Environment variables**: `KITH_*` overrides, the secret variables and
  their `*_FILE` variants.
* **CLI**: `kith run`, `config check`, `config env`, `healthcheck`, `version`
  and their flags.
* **Chat commands**: `!agent …` names, arguments and who may run them.
* **Metrics**: `kith_*` names and labels; alert rules depend on them.
* **HTTP endpoints**: `/healthz`, `/readyz`, `/metrics`.
* **Data**: the database schema (migrations), the data directory layout and
  the recovery-key file.

Not covered: Go packages under `internal/` (not importable), log message
wording, and the exact text kith writes in rooms.

## Before 1.0

Until `1.0.0`, a minor release (`0.x.0`) may contain breaking changes. Every
breaking change is listed under a **Breaking** heading in the changelog with
the steps to upgrade. Patch releases (`0.x.y`) never break anything.

## Migrations

Database migrations run automatically on start and only move forward. kith
refuses to start on a schema newer than itself, so downgrading means restoring
a backup taken before the upgrade (see
[operations.md](operations.md#upgrades)).

## Release process

1. Move the **Unreleased** entries in `CHANGELOG.md` under the new version and
   date.
2. Tag the commit on `main`: `git tag -a vX.Y.Z -m vX.Y.Z && git push origin vX.Y.Z`.
   Release candidates use `vX.Y.Z-rc.N`.
3. The `release` workflow tests the tag, builds signed binaries and a signed
   multi-arch image with SBOMs and provenance, and opens a **draft** GitHub
   release. Pre-releases get only their exact image tag, never `latest`.
4. Check the draft (artifacts, `cosign verify`; see
   [operations.md](operations.md#verifying-releases)), paste the changelog
   section into the notes, and publish.

## Supported versions

Until 1.0, only the latest release receives fixes, including security fixes
(see [SECURITY.md](../SECURITY.md)).
