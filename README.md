# Address Intelligence Service (Lima)

A service that normalizes and geolocates Peruvian addresses. It turns free-form input such as `Clle. Los Sáuces #245, Ate, Lima` into structured components, an official district code (ubigeo) and coordinates, and flags every decision that needs human review.

Built from scratch in Go with no external dependencies in the core, PostgreSQL + PostGIS for the control plane, and OpenStreetMap as the open geographic source.

**Highlights**

- Deterministic normalizer: 125 test cases and 100% idempotence. It scores 99.2% on the synthetic golden set and 75.6% on real, hand-labelled addresses.
- In-memory resolver: about 33 µs per address, and `/v1/geocode/batch` resolves 1,000 addresses in about 22 ms.
- Review queue with a map, pin validation and an immutable audit trail. Verified addresses feed back into the resolver.
- Ships as a 15.6 MB Docker image, with an OpenAPI spec, per-client API keys and `/metrics`.

**Docs:** [Status and blockers](docs/estado.md) · [Runbook](docs/runbook.md) · [Operators guide](docs/guia-operadores.md) · [API (OpenAPI)](docs/openapi.yaml) · [Full plan](docs/plan.md) · [Setup](docs/SETUP.md) · [Architecture decisions](docs/adr/)

<sub>The detailed docs under `docs/` are written in Spanish.</sub>

## Quick start

Requires Go 1.22 or later. No external dependencies.

```bash
make test     # 125 normalization cases + idempotence + catalog + geometry
make bench    # normalizer latency
make run      # server on :8080
make catalog  # rebuild data/catalog/ubigeos.json from the INEI spreadsheet
make osm      # download Lima and Callao boundaries, addr:* points and streets from OpenStreetMap (data/osm, not versioned)
make golden   # generate data/geo/districts.json and goldenset/golden_v1.csv (never overwrites the frozen test split)
make eval     # evaluate the normalizer on the golden set (fails if G1 on test < 95%)
make db-up    # local PostgreSQL + PostGIS with the v0 schema (migrations/)
make snapshot # build the resolver snapshot from OSM (data/snapshot, not versioned)
make geoeval  # resolver error in meters on the test split
make dbload   # load ubigeos, polygons, streets, segments and anchors from the snapshot into PostGIS
make control  # admin with the review queue at http://localhost:8090/admin/
make snapshot-db  # snapshot + verified addresses from the database (closes the loop)
```

### Normalize

```bash
curl -s localhost:8080/v1/normalize \
  -d '{"address":"Clle. Los Sáuces #245, Ate, Lima, Lima"}'
```

The response includes the normalized text, its components (street type, name, number, block/lot, neighborhood...), the detected location with its ubigeo and source, a `match_key`, a `phonetic_key`, and a list of `flags` for everything that was ambiguous or applied with caution.

The location (district, province, department) can come in separate fields, concatenated in `address`, or mixed. A `ubigeo` field is also accepted.

### Geocode

```bash
curl -s localhost:8080/v1/geocode \
  -d '{"external_id":"PED-1","address":"Av. Arequipa 2450","district":"Lince"}'
```

Response formats (`?format=`, also on `/v1/geocode/batch`):

- `standard` (default): the full resolver result.
- `report`: a door-delivery status (`MATCH`, `APPROXIMATE`, `CLARIFY`, `UNVERIFIED`, `OUT_OF_SCOPE`, `INVALID`), the normalized address, the coordinate with its source (`CATASTRO_MUNICIPAL`, `GPS_ENTREGA`, `OPERADOR`, `OSM`…), timings, warnings and an error.
- `simple`: status, address, coordinate, precision and confidence.

Only a `MATCH` carries a delivery coordinate (`usable_for_delivery: true`). Any other status puts its point in `approximate_location`, which must not be used as a destination. `confidence` = `street_confidence` (the street is the right one) × `location_confidence` (the point falls within its precision's threshold, calibrated against delivery GPS).

Add `"scope": ["150122"]` to a request to limit answers to the client's area: anything outside comes back `OUT_OF_SCOPE`, even inside the service's coverage.

### Benchmark

```bash
go run ./cmd/benchmark -cases testdata/benchmark/miraflores.json -out data/benchmark/resultados.json
go run ./cmd/benchmark -district Miraflores -out data/benchmark/con_distrito.json   # district sent as a field
```

It writes every answer in the `report` format and prints the comparison against the expected action. A `MATCH` with the wrong street or number counts as the dangerous error.

### Control plane (review queue)

1. Run `make db-up`, `make snapshot` and `make dbload`. The database and the snapshot must be the same version; the admin checks this on startup.
2. Create a token for each operator and store only its hash in `data/private/operators.json`:
   ```bash
   go run ./cmd/control -hash-token "<token>"
   # {"<hash>": {"name": "ana", "role": "operador"}}
   ```
3. Run `make control` and open `http://localhost:8090/admin/`. Upload a CSV (`external_id,address,number,district,...`). Addresses that need review go into the queue, prioritized by frequency. Each pin is validated: a pin outside the district, or more than 100 m from the chosen street, asks for confirmation. Every decision is stored as an immutable observation with its audit record.
4. `make snapshot-db` rebuilds the snapshot with the verified addresses. The next time the same address arrives, the resolver accepts it on its own (`resolution_type: VERIFIED`).

## Project structure

```text
cmd/resolver/            HTTP server: /healthz, /v1/normalize and /v1/geocode (when a snapshot is present)
cmd/snapshotbuild/       builds the resolver's in-memory snapshot (streets, anchors, areas)
cmd/geoeval/             measures resolver error in meters
cmd/dbload/              loads the control plane into PostGIS
cmd/control/             admin: review queue with a map (MapLibre) and its API
cmd/gpsimport/           delivery GPS -> ground-truth coordinates (ADR 0005)
cmd/catalogbuild/        builds the catalog from the INEI ubigeo spreadsheet
cmd/osmfetch/            downloads raw OpenStreetMap data (Overpass API)
cmd/catastrofetch/       downloads Miraflores municipal door numbering (GEOIDEP; ADR 0007)
cmd/accuracy/            per-district accuracy against delivery GPS, cross-validated
cmd/benchmark/           runs a case set (testdata/benchmark) and writes report-format answers
cmd/goldengen/           generates district boundaries and the golden set from OSM
cmd/goldeneval/          evaluates the normalizer against the golden set
cmd/sampleprofile/       profiles a real sample (data/private) with the normalizer; output is not versioned
internal/txt/            text utilities (accents, keys, simple phonetics)
internal/catalog/        ubigeo catalog and lookup by name
internal/normalizer/     normalization pipeline and location detection
internal/geo/            polygons, point-in-polygon and district boundaries
internal/golden/         golden-set CSV format
internal/snapshot/       resolver snapshot format
internal/resolver/       street lookup, house-number interpolation and risk-based decisions
internal/api/            data-plane HTTP: batch, API keys, limits, metrics, events
internal/control/        review queue on PostGIS and its UI
internal/truth/          delivery GPS validation
migrations/              PostgreSQL + PostGIS schema for the control plane
deploy/                  docker compose for the local database
data/catalog/            ubigeos.json (INEI 2022, 1,891 districts, generated) and ubigeos_seed.json (Lima/Callao aliases and zones)
data/geo/districts.json  boundaries of the 50 districts of Lima and Callao (OSM, ODbL, generated)
data/rules/lexicon.json  rule dictionaries
data/config/zones.json   active coverage zones
testdata/                normalizer test cases (language-independent format)
goldenset/               golden set (see goldenset/README.md)
docs/                    plan, setup guide and ADRs
```

## Workflow

1. Find an address that normalizes incorrectly.
2. Add it as a case in `testdata/normalize_cases.json` (it fails for now).
3. Adjust `data/rules/lexicon.json` or the code until it passes.
4. If the behavior changed, bump `Version` in `internal/normalizer/normalizer.go`.

## Status

- **Done — normalization.** Cleanup, tokenization, position-aware abbreviations, and parsing of street, number, block/lot, interior, neighborhood and reference. Department/province/district detection with precedence and ambiguity rules, zone coverage, `/v1/normalize`.
- **Done — golden sets.** Lima and Callao district boundaries from OSM. A street golden set (`golden_v1.csv`, 2,463 rows) and a block/lot golden set with real OSM neighborhoods and informal settlements (`golden_mzlt_v1.csv`, 1,014 rows), with a frozen test split and an evaluator. With `normalizer/0.8.0`, G1 reaches 99.2% on test, with 0 wrong ubigeos and 100% idempotence. **This is not real-world accuracy**: the noise is synthetic (see `goldenset/README.md`).
- **Done — first real sample.** 600 real addresses from a partner's operation, kept in `data/private/` and not versioned. Using the location fields, the ubigeo matches the source system in 99.3% of cases.
- **Done — real labelled set.** 200 real addresses labelled by an LLM and reviewed by Claude following `docs/convenciones-etiquetado.md`, without a full human review. On them, G1 reaches **75.6% on test** (45 rows never used for tuning) and 96.3% on dev, with 0 wrong ubigeos.
- **Done — Phase 2 v0.** PostGIS schema, a snapshot with 30,870 OSM streets (same-name streets within a district kept apart) and 16k anchors, an in-memory resolver (~33 µs per address) and `POST /v1/geocode`. Against OSM points on test, AUTO_ACCEPT covers 8% with 4.5% error (more than 50 m), and 45% goes to review. OSM is not enough as ground truth (ADR 0005): the 1–2% target will be measured against validated delivery GPS.
- **Done — platform and Phase 3 v0.** `/v1/geocode/batch` (1,000 addresses in ~22 ms), API keys with per-client limits, `/metrics`, asynchronous events without address data, a 15.6 MB Docker image and OpenAPI v0. PostGIS streets with stable ids. An admin with a prioritized queue, a map, pin validation, immutable observations and auditing. Verified addresses flow back into the snapshot and resolve on their own.
- **Next.** Measure against delivery GPS (ADR 0005). Resolve the 16 open labelling questions. Get a second real sample to measure without overfitting. Add `number` and `reference` fields to `/v1/normalize`. Ingest streets into the data model (Phase 2).
- **Catalog.** National coverage (INEI 2022, 1,891 districts). District 1,892, created later, is missing: add it to `ubigeos_seed.json` and run `make catalog`. Only `LIMA_METRO` is active in `data/config/zones.json`.
- **Repeated names across the country** (Miraflores, San Miguel, Surco...). If exactly one falls inside an active zone, that one is chosen and flagged with `DISTRICT_BY_ACTIVE_ZONE`. Activating more zones can make names that resolve today ambiguous.
