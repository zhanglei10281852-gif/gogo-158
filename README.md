# newenergy-port

A self-contained Go backend that coordinates the new-energy export peak
season across four parties — shipping agents, cargo owners, port hazardous
cargo yards and supervision companies — around four business lines:

1. **舱位预订 (slot booking)** — orders, lock within 2h, deposit within 4h,
   public slot pool, per-owner-per-voyage 30-cabinet limit.
2. **危申报批 (hazardous declaration)** — submit ≥72h before loading, unique
   container number per declarer, customs approve/reject.
3. **在途温度上报 (in-transit temperature)** — deviation freezes the port
   appointment and notifies carrier + receiver.
4. **到港放行 (port release)** — booked / frozen / released appointment
   lifecycle driven by declaration approval and transit status.

Failure recovery is built in: lapsed reservations are swept by a background
scheduler, duplicate declarations roll back quota, and a customs rejection
or ship delay releases quota and defers the reservation to the next sailing
while preserving the original port order and destination priority.

## Technology

- Go 1.26, standard library only (no external dependencies).
- JSON over HTTP using the enhanced `net/http` ServeMux.
- Thread-safe in-memory store as the concurrency and persistence boundary.
- Background scheduler for deadline sweeps.

## Layout

```
cmd/server/            HTTP server entry point
internal/config/       operational configuration (windows, limits, port)
internal/domain/       pure domain aggregates and state machines
internal/store/        in-memory persistence + concurrency boundaries
internal/notify/       outbound notification abstraction
internal/app/          application service orchestration + fake clock
internal/scheduler/    background deadline sweeper
internal/httpapi/      HTTP handlers and routing
```

## Configuration

Defaults are defined in `internal/config/config.go`:

| Setting | Default | Meaning |
|---|---|---|
| `HTTPAddr` | `:52047` | listen address |
| `LockWindow` | 2h | time to lock slots after ordering |
| `DepositWindow` | 4h | time to pay deposit after ordering |
| `MaxContainersPerOwner` | 30 | cabinets per owner per voyage |
| `DeclarationLeadTime` | 72h | min time before ETD to declare |
| `SchedulerInterval` | 30s | sweeper cadence |

## Running locally

```
go run ./cmd/server
```

The service listens on `http://localhost:52047`.

## Main HTTP API

All bodies are JSON. Path parameters use `{id}` / `{container}`.

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/api/voyages` | register a voyage |
| `GET` | `/api/voyages/{id}` | voyage info + available slots |
| `POST` | `/api/reservations` | place an order |
| `GET` | `/api/reservations/{id}` | reservation status |
| `POST` | `/api/reservations/{id}/lock` | lock slots |
| `POST` | `/api/reservations/{id}/deposit` | pay deposit (allocates slots) |
| `POST` | `/api/reservations/{id}/reactivate` | reactivate a deferred reservation |
| `POST` | `/api/declarations` | submit a hazardous declaration |
| `POST` | `/api/declarations/{id}/approve` | customs approval (+ books port slot) |
| `POST` | `/api/declarations/{id}/reject` | customs rejection (+ rollback/defer) |
| `POST` | `/api/transit/init` | start temperature monitoring |
| `POST` | `/api/transit/report` | report a temperature reading |
| `POST` | `/api/appointments/{container}/resolve` | clear a deviation freeze |
| `POST` | `/api/appointments/{container}/release` | release a port slot |
| `POST` | `/api/voyages/{id}/delay` | report a ship delay (defer to next) |
| `POST` | `/api/sweep` | run the deadline sweeper once |
| `GET` | `/api/health` | health check |

### Example flow

```bash
# register a voyage with a next sailing
curl -s -X POST localhost:52047/api/voyages \
  -H 'content-type: application/json' \
  -d '{"id":"v1","ship_name":"MV Aurora","carrier_id":"c1","etd":"2026-08-20T08:00:00Z","total_slots":10,"port_sequence":["SHA","SGP","ROT"],"destination":"ROT","next_voyage_id":"v2"}'

# place an order
curl -s -X POST localhost:52047/api/reservations \
  -H 'content-type: application/json' \
  -d '{"cargo_owner_id":"owner-1","receiver_id":"recv-1","voyage_id":"v1","destination":"SGP","container_count":2}'

# lock then pay the deposit (returns the reservation id from the previous step)
curl -s -X POST localhost:52047/api/reservations/1/lock
curl -s -X POST localhost:52047/api/reservations/1/deposit
```

## Testing

```
go fmt ./...
go mod tidy
go mod verify
go list -mod=readonly -m all
go build ./...
go test -timeout=120s -count=1 ./...
```

Tests cover normal paths, error paths, state transitions, concurrent slot
allocation, deadline sweeps and failure recovery (quota rollback, deferral,
temperature deviation), with no dependency on external services. A fake
clock drives all time-based behaviour deterministically.

## Docker

Build and run with the fixed port mapping:

```
docker build -t newenergy-port .
docker run --rm -p 52047:52047 newenergy-port
```

Multi-architecture builds (amd64 + arm64) use BuildKit cross-compilation:

```
docker buildx build --platform linux/amd64,linux/arm64 -t newenergy-port .
```

The final image is distroless and contains only the compiled server binary,
exposing port `52047`.
