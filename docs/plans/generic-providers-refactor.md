# Plan: Generic Multi-Provider & Full-Modality Refactor

## Decisions Locked
1. **Stay on Go** — hot path is network-bound (~0.5–3ms proxy overhead); fix the duplicate `effortOf` JSON parse in Go.
2. **Keys live under Providers** — shared across clients by default, with optional `clients: [...]` scoping for per-app restricted keys (e.g. kenari).
3. **Kenari-only features** — keep `POST /v1/x/search` (used by `aixell`, isolated to `kenari` adapter); drop kenari-shaped `GET /v1/usage`, `GET /v1/account/balance`, `GET /v1/account/quota`; isolate kenari catalog/probe/quota/error-codes strictly inside `internal/provider/kenari`.
4. **Protocol handling (Option A)** — pass-through with native protocol capability filtering (no lossy cross-protocol translation).
5. **Canonical currency & timezone** — normalize internal pricing, ranking, and SQLite cost storage to **USD**; configurable display currency (`USD` default, `IDR` optional) and browser-local timezone in UI.
6. **Phase 1 provider adapters** — `openai`, `openrouter`, `anthropic`, `gemini`, `typesafe`, `kenari`.
7. **Downstream adjustments** — update `aixell/data/providers/xellter.js`, Hermes `default` & `polifin` configs, `xellter.yaml`, and `~/infra/REGISTRY.md` (skip `anxell`). Never restart services without owner permission.

---

## Phases

### Phase 1: Provider Registry, Config & Normalized USD Catalog
- Create `internal/provider/` with `Adapter` interface (`Type`, `Protocols`, `FetchCatalog`, `PrepareRequest`, `ClassifyError`, plus optional `AccountPoller` & `KeyProber`) and adapters for `openai`, `openrouter`, `anthropic`, `gemini`, `typesafe`, `kenari`.
- Refactor `internal/config/`:
  - Uniform `providers:` list (no mandatory `kenari` default; legacy `kenari:` YAML auto-migrates on load).
  - Move `Keys []ProviderKey` under `Provider` (optional `Clients []string` scoping; legacy `client.keys` auto-migrates into providers on load).
  - Canonical USD fields (`daily_cap_usd`, `spend_spike_min_usd`, `display_currency`, legacy `*_idr` auto-migrated on load).
  - Add `"rerank"` to `Categories` alongside `chat`, `images`, `videos`, `audio_speech`, `audio_transcription`, `music`, `systemone`, `embeddings`.
- Refactor `internal/catalog/`:
  - Canonical USD pricing (`InUSD`, `OutUSD`, `CachedUSD`, `CacheWriteUSD`, `Line.USD`) and `Protocols []string` on `Model`.
  - Remove `first`-provider privilege in `catalog.Merge`; every provider degrades independently.
- Fix `internal/bench/bench.go`: match leaderboards using `m.WireID()` instead of qualified `<provider>/<model>`.

### Phase 2: Upstream Pool, Ranking, Routing & Store
- Refactor `internal/upstream/`:
  - Provider-owned key pool (`KeysFor(client, model)` checks provider match + optional client scoping).
  - Provider-scoped rate limiting/error classification via `Adapter.ClassifyError`; kenari 3-tier `FreeTier`/plan limits apply **only** to `type: kenari` providers.
- Refactor `internal/rank/`: rank on canonical `CostUSD`/`ListCostUSD`, generic billing classes (`free`, `covered`, `payg`).
- Refactor `internal/route/`:
  - Add Gemini (`/v1beta/models/*:generateContent`, `:streamGenerateContent`) and Rerank (`/v1/rerank`) to `modalityOfPath`.
  - Filter candidates by native protocol compatibility for the incoming request path.
- Refactor `internal/store/` & `internal/spend/`: canonical USD cost with one-time non-destructive SQLite migration (`kv['currency_migrated_usd']`).

### Phase 3: Proxy, All Modalities & App Wiring
- Refactor `internal/proxy/`:
  - Delegate upstream auth headers and target URL/path rewriting to `Adapter.PrepareRequest`.
  - Add Gemini URL-path model extraction/rewriting and `usageMetadata` token parsing.
  - Add `/v1/rerank` support and Responses `input`-based `sessionKey`.
  - Fix duplicate `effortOf` JSON body parse.
  - Drop `GET /v1/usage`, `GET /v1/account/balance`, `GET /v1/account/quota`; keep `POST /v1/x/search` (via kenari search capability key) and `GET /v1/session`.
  - Update `/v1/models` to report provider ID as `owned_by` and USD pricing.
- Refactor `internal/app/`: dispatch catalog fetch, optional `KeyProber`, and optional `AccountPoller` through `internal/provider/` registry.

### Phase 4: Admin API, Web UI & CLI
- Update `internal/admin/` and `web/src/`:
  - Providers card supports adding/editing/removing any provider with `type` selector and managing provider-owned keys (with optional client scope).
  - Dynamic display currency (`USD` default, `IDR` optional) and browser-local timezone; remove hardcoded `Rp`, `id-ID`, `Asia/Jakarta`, `kn-…`, `BUILT_IN = 'kenari'`.
  - Conditionally render plan/balance/search UI only when a configured provider reports them.
- Update `cmd/xellter` CLI (`check`, `explain`, `key add -provider`).
- Verify with `./scripts/ci.sh` (web build + gofmt + go vet + full Go test suite).

### Phase 5: Downstream Apps, Config & Docs
- Update `~/apps/aixell/data/providers/xellter.js` for USD pricing and remove dropped `/v1/usage` & `/v1/account/*` calls.
- Update Hermes `default` and `polifin` configs (`provider: xellter`, `XELLTER_KEY`) and sync via `scripts/sync-hermes-profile.py`.
- Migrate `~/apps/xellter/xellter.yaml`, update `~/infra/REGISTRY.md`, run secret scan, and ask owner before restarting live services.
