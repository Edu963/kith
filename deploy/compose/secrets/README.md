# Secrets for the Compose deployment

Each secret is one file in this directory. kith reads them through the
`*_FILE` variables in `docker-compose.yml`. Nothing here is committed to git
except this README.

| File | Needed | What it is |
|---|---|---|
| `matrix_password` | yes | Password of the bot's Matrix account (or use an access token instead: mount `matrix_access_token` and set `KITH_MATRIX_ACCESS_TOKEN_FILE`) |
| `pickle_key` | yes | Encrypts the bot's E2EE keys at rest. **Back it up.** Losing it makes the stored keys unreadable |
| `anthropic_api_key` | with `provider: anthropic` | Your Anthropic API key |
| `recovery_key` | after the first start | Move `/data/recovery-key.txt` here (see `docs/operations.md`) |
| `postgres_password` | with the postgres profile | Password for the bundled Postgres |
| `postgres_dsn` | with the postgres profile | `postgres://kith:<postgres_password>@postgres:5432/kith?sslmode=disable` |

## Create them

```sh
cd deploy/compose/secrets
printf '%s' 'the-bot-password'  > matrix_password
openssl rand -hex 32            > pickle_key
printf '%s' 'sk-ant-...'        > anthropic_api_key
```

Use `printf '%s'` (no trailing newline) or an editor. Surrounding whitespace is
trimmed either way.

## Permissions

kith runs as user `65532` inside the container and must be able to read the
files. Give them to that user and lock the directory down:

```sh
sudo chown -R 65532:65532 .
sudo chmod 700 .
sudo chmod 400 ./*
```

To edit a secret later, use `sudo`.

## Troubleshooting

* `read KITH_PICKLE_KEY_FILE: open /run/secrets/pickle_key: no such file or directory`:
  the file is missing or misnamed.
* `... permission denied`: the file isn't readable by `65532` (see above). On
  SELinux hosts the `:z` mount option in `docker-compose.yml` relabels the
  files; keep it.
