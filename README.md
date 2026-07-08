# Video Compressor

FFmpeg-based video and image compression microservice. Exposes a REST API, processes jobs asynchronously via RabbitMQ workers, tracks progress in real time through SSE (Server-Sent Events), and pushes compressed output to local disk or an S3-compatible bucket with a signed completion webhook.

## Architecture

```
Client --HTTP--> [ API (Gin) ] --publish--> [ RabbitMQ ] --consume--> [ Worker Pool ]
                      |                                                     |
                      +----(SSE/status)---> [ Redis Pub/Sub ]  <--publish---+
                      |                                                     |
                      +----(persist)-----> [ PostgreSQL ] <--(update)-------+
                                                                            |
                                          [ Storage: local disk | S3 ] <----+
                                                                            |
                                          [ signed webhook -> backend ] <---+
```

## Tech Stack

| Component | Technology |
|-----------|-----------|
| Language | Go 1.25+ |
| HTTP framework | Gin |
| Video compression | FFmpeg (via `os/exec`) |
| Image compression | FFmpeg (via `os/exec`) |
| Message broker | RabbitMQ |
| Database | PostgreSQL |
| Real-time (SSE) | Redis Pub/Sub |
| Output storage | Local filesystem **or** S3-compatible object store (Railway Bucket / MinIO / AWS) |
| Completion callback | Signed webhook (HMAC-SHA256) |
| API documentation | Swagger / OpenAPI 2.0 |
| Containerization | Docker (multi-stage build) |

## Security

The service is **fail-closed** and refuses to start unless both of these are set:

- `COMPRESSOR_SERVER_API_KEY` — every `/api/v1/jobs*` request must carry a matching `X-API-Key` header (`/api/v1/health` and `/swagger` stay public).
- `COMPRESSOR_WEBHOOK_SECRET` — completion callbacks are signed with it (see [Webhook](#webhook)).

Outbound requests (source-URL fetches and webhooks) are filtered by an SSRF guard (`internal/netguard`) that rejects private/loopback/link-local targets unless the host is explicitly allow-listed via `COMPRESSOR_WEBHOOK_ALLOWED_HOSTS`.

## Quick Start

### Local development

Prerequisites: Go 1.25+, FFmpeg, PostgreSQL, Redis, RabbitMQ installed locally.

```bash
# Required secrets (fail-closed — the server won't boot without them)
export COMPRESSOR_SERVER_API_KEY="dev-key"
export COMPRESSOR_WEBHOOK_SECRET="dev-webhook-secret"

# Install Go dependencies
make deps

# Run the server
make run

# Or build + run
make build
./bin/server
```

- **API**: http://localhost:8080
- **Swagger UI**: http://localhost:8080/swagger/index.html

### With Docker Compose

> **Note:** `docker-compose.yml` is intentionally **not committed** (it's local dev infra, not part of the shipped image). Provide your own compose file (Postgres + Redis + RabbitMQ + this service) or run the backing services separately. Once a compose file is in place:

```bash
make docker-up     # build + start (docker-compose up -d --build)
make docker-logs   # tail the compressor logs
make docker-down   # stop
```

## API Endpoints

All `/api/v1/jobs*` routes require the `X-API-Key` header.

| Method | Route | Description |
|--------|-------|-------------|
| `POST` | `/api/v1/jobs` | Submit a compression job |
| `GET` | `/api/v1/jobs` | List jobs (pagination, status filter) |
| `GET` | `/api/v1/jobs/:id` | Get job status |
| `GET` | `/api/v1/jobs/:id/events` | **SSE** — real-time stream (progress, completed, failed) |
| `GET` | `/api/v1/jobs/:id/download` | Download compressed file (302 redirect to a presigned URL when S3-backed) |
| `DELETE` | `/api/v1/jobs/:id` | Delete a job and its files |
| `GET` | `/api/v1/health` | Health check (DB, Redis) — public |

### Submit a job

**File upload:**

```bash
curl -X POST http://localhost:8080/api/v1/jobs \
  -H "X-API-Key: $COMPRESSOR_SERVER_API_KEY" \
  -F "file=@video.mp4" \
  -F "type=video" \
  -F "preset=web-optimized"
```

**From a URL:**

```bash
curl -X POST http://localhost:8080/api/v1/jobs \
  -H "X-API-Key: $COMPRESSOR_SERVER_API_KEY" \
  -F "source_url=https://example.com/video.mp4" \
  -F "type=video" \
  -F "preset=mobile"
```

**With custom options and a completion webhook:**

```bash
curl -X POST http://localhost:8080/api/v1/jobs \
  -H "X-API-Key: $COMPRESSOR_SERVER_API_KEY" \
  -F "file=@photo.jpg" \
  -F "type=image" \
  -F 'options={"quality":80,"width":1920,"img_format":"webp"}' \
  -F "webhook_url=https://callback.example.com/done"
```

### Response

```json
{
  "id": "550e8400-e29b-41d4-a716-446655440000",
  "status": "pending",
  "type": "video",
  "original_filename": "video.mp4",
  "progress": 0,
  "input_size": 104857600,
  "output_size": 0,
  "compression_ratio": 0,
  "created_at": "2026-04-03T12:00:00Z"
}
```

### Real-time progress tracking (SSE)

```bash
curl -N http://localhost:8080/api/v1/jobs/550e8400/events \
  -H "X-API-Key: $COMPRESSOR_SERVER_API_KEY"
```

Events received:

```
event: connected
data: {"job_id":"550e8400"}

event: progress
data: {"job_id":"550e8400","progress":45,"status":"processing"}

event: completed
data: {"job_id":"550e8400","status":"completed","download_url":"/api/v1/jobs/550e8400/download","compression_ratio":0.52}
```

The stream automatically closes after a `completed` or `failed` event.

### Download result

```bash
curl -OL http://localhost:8080/api/v1/jobs/550e8400/download \
  -H "X-API-Key: $COMPRESSOR_SERVER_API_KEY"
```

When output is stored on S3 the endpoint returns a `302` to a short-lived (5 min) presigned URL, so egress goes straight from the bucket; use `-L` to follow it. With local storage the file is streamed directly.

## Compression Presets

### Video

| Preset | Codec | CRF | Max width | Max duration | Use case |
|--------|-------|-----|-----------|--------------|----------|
| `web-optimized` | H.264 | 23 | 1920px | 185s (~3 min) | Default — good size/quality tradeoff |
| `mobile` | H.264 | 28 | 1280px | 185s (~3 min) | Lightweight files for mobile |
| `archive` | H.264 | 18 | original | unlimited | High quality archival |
| `h265-efficient` | H.265 | 28 | 1920px | unlimited | Maximum compression (HEVC) |

Sources longer than a preset's max duration are rejected server-side (the product rule that guide videos are short tours — clients pre-check but can't be trusted alone).

### Image

| Preset | Format | Quality | Max width | Use case |
|--------|--------|---------|-----------|----------|
| `web-optimized` | WebP | 80 | 1920px | Default — web images |
| `thumbnail` | JPEG | 70 | 320px | Thumbnails |
| `mobile` | WebP | 75 | 1280px | Mobile images |
| `archive` | PNG | 95 | original | Maximum quality |

## Configuration

All configuration is done through environment variables (prefix `COMPRESSOR_`). A `config.yaml` file at the project root (or `/etc/compressor/`) can also be used.

### Server

| Variable | Default | Description |
|----------|---------|-------------|
| `COMPRESSOR_SERVER_PORT` | `8080` | HTTP port |
| `COMPRESSOR_SERVER_HOST` | `0.0.0.0` | Listen address |
| `COMPRESSOR_SERVER_MAX_UPLOAD_MB` | `500` | Max upload size (MB) |
| `COMPRESSOR_SERVER_API_KEY` | *(none)* | **Required.** Expected `X-API-Key` value; server refuses to start if empty |

### Database

| Variable | Default | Description |
|----------|---------|-------------|
| `COMPRESSOR_DATABASE_HOST` | `localhost` | PostgreSQL host |
| `COMPRESSOR_DATABASE_PORT` | `5432` | PostgreSQL port |
| `COMPRESSOR_DATABASE_USER` | `compressor` | DB user |
| `COMPRESSOR_DATABASE_PASSWORD` | `compressor` | DB password |
| `COMPRESSOR_DATABASE_DBNAME` | `compressor` | Database name |
| `COMPRESSOR_DATABASE_SSLMODE` | `disable` | PostgreSQL SSL mode |

### Redis / RabbitMQ

| Variable | Default | Description |
|----------|---------|-------------|
| `COMPRESSOR_REDIS_ADDR` | `localhost:6379` | Redis address |
| `COMPRESSOR_REDIS_PASSWORD` | *(empty)* | Redis password |
| `COMPRESSOR_REDIS_DB` | `0` | Redis DB index |
| `COMPRESSOR_RABBITMQ_URL` | `amqp://guest:guest@localhost:5672/` | RabbitMQ URL |

### Storage

| Variable | Default | Description |
|----------|---------|-------------|
| `COMPRESSOR_STORAGE_DRIVER` | `local` | Output backend: `local` or `s3` |
| `COMPRESSOR_STORAGE_BASE_PATH` | `./data` | Local staging/output directory (always used for temp files) |
| `COMPRESSOR_STORAGE_S3_ENDPOINT` | *(empty)* | S3 endpoint (e.g. Railway Bucket / MinIO URL) |
| `COMPRESSOR_STORAGE_S3_REGION` | `auto` | S3 region |
| `COMPRESSOR_STORAGE_S3_BUCKET` | *(empty)* | Bucket name |
| `COMPRESSOR_STORAGE_S3_ACCESS_KEY_ID` | *(empty)* | Access key ID |
| `COMPRESSOR_STORAGE_S3_SECRET_ACCESS_KEY` | *(empty)* | Secret access key |
| `COMPRESSOR_STORAGE_S3_FORCE_PATH_STYLE` | `false` | `true` for MinIO, `false` for virtual-hosted (Railway Buckets) |

### Webhook

| Variable | Default | Description |
|----------|---------|-------------|
| `COMPRESSOR_WEBHOOK_SECRET` | *(none)* | **Required.** HMAC key for signing callbacks; server refuses to start if empty |
| `COMPRESSOR_WEBHOOK_TIMEOUT_SECONDS` | `15` | Per-attempt HTTP timeout |
| `COMPRESSOR_WEBHOOK_ALLOWED_HOSTS` | *(empty)* | Comma-separated hosts allowed even if they resolve to a private IP (e.g. a backend on the private network) |

### Worker

| Variable | Default | Description |
|----------|---------|-------------|
| `COMPRESSOR_WORKER_VIDEO_WORKERS` | `2` | Number of video workers |
| `COMPRESSOR_WORKER_IMAGE_WORKERS` | `4` | Number of image workers |

## Make Commands

```bash
make deps          # go mod tidy
make build         # Compile binary to bin/
make run           # Run in development mode
make test          # Run tests
make swagger       # Regenerate Swagger docs (requires swag CLI)
make docker        # Build Docker image
make docker-up     # Start docker-compose (build + up)
make docker-down   # Stop docker-compose
make docker-logs   # Tail compressor service logs
make fmt           # Format + vet
make clean         # Clean bin/ and data/
```

## Backend Integration

### Typical flow (webhook-driven, recommended)

1. Your backend calls `POST /api/v1/jobs` (with `X-API-Key`) supplying a `webhook_url`, and gets back a `job_id`.
2. The service compresses, uploads the output, and POSTs a signed callback to `webhook_url` on completion or failure.
3. Your backend verifies the signature, then downloads via `GET /api/v1/jobs/:id/download` (or reads `output_key` directly from the bucket).

### Typical flow (SSE-driven)

1. `POST /api/v1/jobs` → get `job_id`.
2. Open an SSE connection on `GET /api/v1/jobs/:id/events` to track progress.
3. On the `completed` event, download via `GET /api/v1/jobs/:id/download`.

### Via message broker (decoupled)

The service consumes RabbitMQ messages on two queues:
- `compression.jobs.video` — video jobs
- `compression.jobs.image` — image jobs

Failed jobs are routed to `compression.jobs.dlq` (dead letter queue).

### Webhook

Pass a `webhook_url` when creating a job to receive an HTTP `POST` callback when processing completes or fails. Delivery is retried up to 3× and each request carries:

- `X-Compressor-Timestamp` — unix seconds
- `X-Compressor-Signature` — `sha256=` + hex `HMAC_SHA256(secret, timestamp + "." + body)`

Verify the signature backend-side using `COMPRESSOR_WEBHOOK_SECRET`. Payload:

```json
{
  "job_id": "550e8400-e29b-41d4-a716-446655440000",
  "status": "completed",
  "output_key": "550e8400/compressed_video.mp4",
  "mime_type": "video/mp4",
  "output_size": 54525952,
  "compression_ratio": 0.52
}
```

On failure, `status` is `"failed"` and `error` carries the reason.

## Project Structure

```
cmd/server/main.go              -- Entry point (config load, fail-closed checks, migrations, wiring)
internal/
  api/                          -- HTTP layer (handlers, SSE, router, middleware)
  broker/                       -- Message broker abstraction + RabbitMQ implementation
  worker/                       -- Worker pool + job processing + signed webhook client
  compress/                     -- FFmpeg wrappers (video + image) + presets
  storage/                      -- Storage abstraction + local filesystem + S3 implementations
  netguard/                     -- SSRF guard for outbound fetches/webhooks
  model/                        -- Job model
  config/                       -- Configuration (viper)
docs/                           -- Generated Swagger docs
migrations/                     -- SQL scripts
Dockerfile                      -- Multi-stage build
Makefile                        -- Development commands
```

> `docker-compose.yml` and `.env*` are gitignored (local dev infra / secrets) and are not part of this repository.
