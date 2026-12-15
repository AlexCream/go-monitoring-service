# go-monitoring-service

Internal monitoring service in Go: collects resource usage and logs from the platform's Docker containers, stores them, and serves them to the admin panel.

Part of a three-service backend I designed and built as project lead: [go-identity-service](https://github.com/AlexCream/go-identity-service), [go-content-service](https://github.com/AlexCream/go-content-service) and **go-monitoring-service** (this one). The platform runs in production.

## Features
- Periodic collection of container status, CPU and memory usage
- Log ingestion with level detection (structured JSON and plain text), plus archiving to S3-compatible storage
- PostgreSQL and Redis status checks
- **Isolated by design:** it publishes no port; the admin panel reaches it through the content service, and it reads Docker only through a read-only socket proxy
- Endpoints protected with JWTs verified through the identity service's JWKS

## Tech stack
Go 1.26 · PostgreSQL (pgx) · Redis · MinIO client (S3) · Docker Engine API · golang-migrate · JWT/JWKS · OpenAPI · Bruno

## Numbers
- 8 API paths documented in OpenAPI
- 11 test files, about 7k lines of Go

## Project structure
```
cmd/              service entry point
internal/
  monitor/        collector, models and HTTP transport
  docker/         Docker Engine API client (via read-only proxy)
  auth/           JWT verification
  infrastructure/ postgres, redis, object storage, migrations
migrations/       SQL migrations
docs/             openapi.yaml, Bruno collection, development notes (Spanish)
```

## Running locally
```bash
cp .env.example .env     # fill DATABASE_URL, REDIS_ADDR, DOCKER_HOST (read-only proxy), OBJECT_STORE_*
docker build -t monitoring:local .
docker run --env-file .env monitoring:local
```
More detail in [docs/DESARROLLO.md](docs/DESARROLLO.md).

## Notes
This repository is a cleaned copy of production code: no history, no credentials, and project-specific names replaced with generic ones (`TurismoApp`, `example.com`).
