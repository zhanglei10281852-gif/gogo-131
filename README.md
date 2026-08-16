# reefer-scheduler

A production-shaped Go backend that schedules cold-box (reefer) slot capacity
for three classes of temperature-sensitive freight during peak-season booking:

- 储能柜 (energy storage cabinets)
- 动力电池 (power batteries)
- 光伏组件 (photovoltaic modules)

It chains the five operational workflows — **订舱锁舱 → 温控方案确认 → 报关单证回传 → 装船绑扎 → 到港交付** — and enforces the dispatch rules around temperature excursions, same-customer slot adjacency, cabin exclusivity, customs deadlines, port rerouting, slot-race conflict resolution, and probe-loss recovery.

## Architecture

```
cmd/server/          HTTP entrypoint, wiring & graceful shutdown
internal/config/     Environment-driven configuration
internal/domain/     Entities, value objects and the workflow state machine
internal/store/      Concurrency-safe in-memory repository + JSON snapshot
internal/service/    Booking allocation, conflict resolution, monitoring, background scheduling
internal/transport/  Standard-library HTTP router & handlers
```

The store serialises every mutation through a single write lock, so compound
operations (allocation, displacement, release + waitlist promotion) execute
atomically. There are no external dependencies — the whole service runs on the
Go standard library.

## Rules implemented

| # | Rule | Where |
|---|------|-------|
| 1 | ±2 °C excursion freezes the slot and notifies the engineer | `monitor.RecordReading` |
| 2 | Same-customer cargos must occupy contiguous slots, else returned for rearrangement | `booking.findWindow` |
| 3 | Power batteries and PV modules cannot share a cabin | `cargo.ConflictsWith`, `cabinCompatible` |
| 4 | Customs not returned 24 h before departure → slots released to waitlist | `scheduler.SweepCustomsDeadlines` |
| 5 | Port rerouting → lashing plan regenerated within 30 min | `scheduler.HandlePortChange` / `SweepLashingDeadlines` |
| - | Two schedulers race a slot → earliest timestamp wins, loser waitlisted + alarm | `booking.Allocate` + `ConflictResolver` |
| - | Probe lost mid-voyage → substitute curve from last reading + safety band; uncalibrated → pending inspection at delivery | `monitor.ReportProbeOffline` / `booking.Deliver` |

## Running

```bash
go run ./cmd/server          # listens on :52334
```

Configuration via environment variables (all optional):

| Variable | Default | Meaning |
|----------|---------|---------|
| `REEFER_HTTP_ADDR` | `:52334` | Listen address |
| `REEFER_CUSTOMS_DEADLINE` | `24h` | Customs-return deadline before departure |
| `REEFER_PORT_CHANGE_WINDOW` | `30m` | Lashing regeneration window |
| `REEFER_MONITOR_INTERVAL` | `30s` | Background sweep cadence |
| `REEFER_SAFETY_THRESHOLD` | `2.0` | Substitute-curve safety band (°C) |
| `REEFER_DEFAULT_TOLERANCE` | `2.0` | Default ±°C excursion tolerance |
| `REEFER_SNAPSHOT_PATH` | _empty_ | JSON snapshot file (persistence) |

## Main HTTP API

Default port **52334**. A fresh instance seeds cabins `C1`–`C3` with six slots each.

| Method | Path | Purpose |
|--------|------|---------|
| `GET`  | `/healthz` | Liveness |
| `POST` | `/api/slots` | Seed cabin slots |
| `GET`  | `/api/slots` | List slots |
| `POST` | `/api/bookings` | Create booking + lock (订舱锁舱) |
| `GET`  | `/api/bookings/{id}` | Get booking |
| `POST` | `/api/bookings/{id}/temp-plan` | 温控方案确认 |
| `POST` | `/api/bookings/{id}/customs` | 报关单证回传 |
| `POST` | `/api/bookings/{id}/lash` | 装船绑扎 |
| `POST` | `/api/bookings/{id}/deliver` | 到港交付 |
| `POST` | `/api/bookings/{id}/readings` | Record temperature reading |
| `POST` | `/api/bookings/{id}/probe-offline` | Report probe loss |
| `POST` | `/api/bookings/{id}/calibrate` | Calibrate probe |
| `POST` | `/api/bookings/{id}/lashing` | Regenerate lashing plan |
| `POST` | `/api/ports/{id}/change` | Port rerouting event |
| `POST` | `/api/bookings/{id}/unfreeze` | Engineer clears freeze |
| `POST` | `/api/bookings/{id}/release` | Release slots + promote waitlist |
| `GET`  | `/api/alarms` | List alarms |
| `GET`  | `/api/waitlist` | List waitlist |

### Example session

```bash
# Seed a cabin, then book one power-battery cargo
curl -s -X POST localhost:52334/api/slots \
  -H 'content-type: application/json' \
  -d '{"cabin_id":"C1","count":4,"capacity":1}'

curl -s -X POST localhost:52334/api/bookings \
  -H 'content-type: application/json' \
  -d '{"customer_id":"cust-1","idempotency_key":"k1",\
       "departure_at":"2026-09-01T00:00:00Z",\
       "cargos":[{"id":"c1","type":"power_battery","target_temp_c":5,"tolerance_c":2,"pieces":10,"volume_m3":1}]}'

# Advance the workflow
curl -s -X POST localhost:52334/api/bookings/bkg-001/temp-plan
curl -s -X POST localhost:52334/api/bookings/bkg-001/customs
curl -s -X POST localhost:52334/api/bookings/bkg-001/lash
curl -s -X POST localhost:52334/api/bookings/bkg-001/deliver
```

## Docker

```bash
docker build -t reefer-scheduler .
docker run --rm -p 52334:52334 reefer-scheduler
```

The Dockerfile is a multi-stage build (`golang:1.26-bookworm` → `gcr.io/distroless/static-debian12`)
that supports `amd64` and `arm64`:

```bash
docker buildx build --platform linux/amd64,linux/arm64 -t reefer-scheduler .
```

## Testing

```bash
go test -timeout=120s -count=1 ./...
```

Tests cover happy-path workflow, error paths, state transitions, concurrent
slot races (with timestamp-based displacement), customs-deadline release,
port-change lashing regeneration, probe-loss substitute curves and the
pending-inspection delivery gate — all without external services.
