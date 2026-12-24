# Contributing

Thank you for contributing to Bosbase!

## Language

Documentation and code comments must be written in **English** (see the full rule in [CLAUDE.md](CLAUDE.md)):

- code comments in every language of the repository;
- `README.md`, `docs/`, `apidocs/` and all other Markdown files;
- commit messages and pull request descriptions.

Localized UI strings (`ui/src/locales/`), test data and translations named `<name>.<language>.md` are the only exceptions.

Run the check before opening a pull request:

```sh
make check-english
```

## Checks

```sh
make lint   # includes check-english
make test
```

## Tests

The Go tests run against a real PostgreSQL server with the `vector` extension.
Use a disposable one: the tests create and drop schemas in it.

```sh
docker run -d --name bosbase-test-pg -p 5433:5432 \
  -e POSTGRES_PASSWORD=pg -e POSTGRES_DB=bb pgvector/pgvector:pg18 \
  -c max_connections=600 -c max_locks_per_transaction=1024 -c fsync=off

export PB_TEST_POSTGRES_URL='postgres://postgres:pg@localhost:5433/bb?sslmode=disable'
export SASSPB_POSTGRES_URL="$PB_TEST_POSTGRES_URL"
make test
```

- The admin UI is embedded in the binary, so `ui/dist` must exist. Build the UI,
  or create a placeholder: `mkdir -p ui/dist && echo x > ui/dist/index.html`.
- The backup tests need `pg_dump` and `psql` (the version of the server or
  newer) and are skipped without them.
- The collections and records used by the tests are in `tests/data/fixture.json`.
