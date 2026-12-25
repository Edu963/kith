# kith with Docker Compose

A production setup for one kith instance. Bring your own Matrix homeserver;
this directory doesn't run one.

1. **Pick a version.** Releases are listed on the GitHub releases page. Always
   pin one: `export KITH_VERSION=0.1.0`.
2. **Edit `kith.yaml`.** Set `matrix.homeserver`, `matrix.user_id`, `admins`
   and the budgets. Everything not listed keeps its default; the annotated
   reference is [`examples/kith.yaml`](../../examples/kith.yaml).
3. **Create the secrets** as described in [`secrets/README.md`](secrets/README.md).
4. **Start it:** `docker compose up -d`, then `curl -s localhost:9090/readyz`.
5. **After the first start**, move the recovery key into `secrets/recovery_key`
   and verify the bot's device. See [docs/operations.md](../../docs/operations.md).

## Postgres instead of SQLite

Create `secrets/postgres_password` and `secrets/postgres_dsn`, set
`storage.driver: postgres` in `kith.yaml`, uncomment `KITH_POSTGRES_DSN_FILE`
in `docker-compose.yml`, and start with the profile:

```sh
docker compose --profile postgres up -d
```

## What the file does for you

* Runs as a non-root user with a read-only root filesystem, no capabilities
  and `no-new-privileges`. kith writes only to the `kith-data` volume.
* Gives kith 30 seconds to stop, so in-flight replies, usage and audit records
  are written before the databases close.
* Publishes the health and metrics port on `127.0.0.1` only.

Run **one** kith container per bot account. Two would fight over the same
Matrix device.
