# Configuration reference

Since ADR 0037 the file holds only the internal settings; `clients[]` below live in the database and are edited in the panel or with `xellter client add` / `key add` (an old file that still has them is moved over once at start).

One YAML file (`xellter -config`, default `xellter.yaml`, or `$XELLTER_CONFIG`). Missing fields take
the defaults below. The panel's Config tab edits the same file, validates it, keeps a history under
the database, table `config_history` (last 50) and can restore a version. Run `xellter check` to validate
without starting.

Unknown keys are ignored — except the ones the rewrite deleted, which are **refused** (see the last
section).

## Shape

```yaml
server:   { listen, data_dir, secrets_file, admin_hosts, max_body_mb, log_retention_days,
            trusted_proxy, session_days, session_max_days, auth_record }
kenari:   { base_url, sync_minutes, user_agent, first_byte_timeout_s, music_timeout_s, account_key_env }
routing:  { rank_refresh_minutes, top_models, evict_errors, evict_window_minutes,
            evict_cooldown_minutes, avoid_sunset_days, retries,
            first_token_timeout_s, slow_first_token_s, fail_percent, health_min_requests,
            health_window_minutes, quarantine_minutes, repin_first_token_s }
clients[]:
  - { name, enabled, purpose, key_hash, key_hint, note,
      keys[]:    { name, key_env },
      presets{}: { <preset name>: { category, optimization, models[], sticky, daily_cap_idr } } }
```

## server

| key | default | meaning |
|---|---|---|
| `listen` | `127.0.0.1:8480` | bind address; must contain `:`. Keep it on loopback and put Tailscale/Caddy/cloudflared in front |
| `data_dir` | `data` | SQLite, catalog cache, secrets, config history. Relative paths resolve against the config file |
| `secrets_file` | `<data_dir>/secrets.env` | `NAME=value` lines, 0600; written by the panel |
| `auth_record` | `<data_dir>/auth-record.json` | admin login record (`xellter admin init`) |
| `admin_hosts` | `[localhost, 127.0.0.1]` | `Host` values allowed to reach the panel; globs allowed; anything else is 404. Add the tailnet name |
| `max_body_mb` | `64` | request body limit (413 above it) |
| `log_retention_days` | `30` | request-log retention; purged every 6 h |
| `trusted_proxy` | `true` | honour the last `X-Forwarded-For` entry, the proxy's own (rate limiting, login) and `X-Forwarded-Proto` (Secure cookie) |
| `session_days` | `7` | a panel login lasts this long after it was last used (renewed at most hourly, ADR 0044) |
| `session_max_days` | `30` | ...and never longer than this after sign-in, however often it is used |

## kenari

| key | default | meaning |
|---|---|---|
| `base_url` | `https://kenari.id` | upstream gateway |
| `sync_minutes` | `10` | catalog refresh interval |
| `user_agent` | `xellter/1.0` | sent upstream; kenari blocks the default Go UA |
| `first_byte_timeout_s` | `60` | how long an attempt may wait for the upstream's response headers; non-streaming requests get 3x. A timeout moves to the next model at once. See also `routing.first_token_timeout_s`, which is about the first token of a stream |
| `music_timeout_s` | `900` | music generation timeout |
| `currency` | `IDR` | currency the provider prices in. Costs are converted to rupiah (ADR 0043) |
| `idr_per_unit` | — | estimated rupiah per 1 unit of `currency`; needed for anything but IDR/USD (USD falls back to the catalog's rate) |
| `account_key_env` | `KENARI_ACCOUNT_KEY` | secret name of an optional full-access key. It only reads plan, usage and balance, never serves a request. Must look like `UPPER_SNAKE` |

## local_models[]

Models served from this machine instead of kenari (ADR 0033, 0034). Optional; empty by default.

```yaml
local_models:
  - id: maleo-small-id
    category: audio_transcription
    base_url: http://127.0.0.1:8490
    model: small-id        # optional: the name the local server knows; defaults to id
  - id: pocket-tts-id
    category: audio_speech
    base_url: http://127.0.0.1:8491
```

| key | meaning |
|---|---|
| `id` | the name a preset can list and the panel shows (owner `local`); letters, digits, dot, dash, underscore; unique |
| `category` | `audio_transcription` or `audio_speech` |
| `base_url` | root of an OpenAI-compatible server (`/v1/audio/transcriptions` or `/v1/audio/speech` is appended); `http` or `https` |
| `model` | name sent to that server in place of `id` |

A local model is free, needs no key (none is sent), and is in the pool of every preset of its category
without being listed. A kenari model with the same id wins. A change takes effect at once.

## routing

Everything a preset or a model decides is not here: the optimization and the stickiness live on the
preset, and RTK, retry-once, key cooldown, the breaker and the reference request are constants. The
panel does not edit `routing`: change it in this file (the Config tab) or through `PUT /api/config`.

**Ranking and eviction after errors**

| key | default | meaning |
|---|---|---|
| `rank_refresh_minutes` | `5` | rebuild every ranking on this interval; also rebuilt after every catalog sync and every config change. `0` turns the timer off (rankings then rebuild only on a sync, a config change or Recalculate). The interval is read at start-up |
| `top_models` | `10` | how many models a preset routes against; 1..50 |
| `evict_errors` | `3` | failures in a row that take a model out of a preset |
| `evict_window_minutes` | `60` | the window those failures are counted in, and the window `health_min_requests` and the failure rate are counted in; >= 1 |
| `evict_cooldown_minutes` | `720` | how long a model stays out after errors, and the most any cooldown can grow to; >= 1 |
| `avoid_sunset_days` | `3` | a model retiring sooner than this is rejected when ranking |

**Speed and reliability (ADR 0029).** A model is judged per client and preset on its own recent requests.
A zero or missing value takes the default.

| key | default | meaning |
|---|---|---|
| `first_token_timeout_s` | `15` | a **streamed chat** answer that sends no first token within this many seconds (plus one second per 10 000 prompt tokens, at most 60) is cancelled and the next model is tried. It counts as a failed request in the model's record. The last model that can still be tried is never timed out. `-1` turns it off |
| `slow_first_token_s` | `10` | a model whose **p99** wait for the first token is above this is taken out of the preset |
| `fail_percent` | `40` | a model that failed this share of its requests (5xx, network error, first-token timeout; not 4xx, not a caller that left) is taken out of the preset. 1..100 |
| `health_min_requests` | `6` | requests inside the window before a model is judged at all. One bad answer never takes a model out. A model coming back from a cooldown is judged on half as many |
| `health_window_minutes` | `60` | how far back the slow/unreliable record of a model looks. Separate from `evict_window_minutes`, which only times the three-errors rule: a short error window must not shrink the record that slowness is judged on (ADR 0046) |
| `retries` | `0` | how many times a retriable failure (5xx, timeout, 429, network) is tried again on the same model before the next model is tried; 0 = no retry; 0 to 5 |
| `quarantine_minutes` | `30` | how long a slow or unreliable model stays out the first time. Each time it comes back and is bad again the time doubles, up to `evict_cooldown_minutes`; a healthy judgement starts it over |
| `repin_first_token_s` | `15` | a session whose pinned model waited longer than this for two of the session's last three requests leaves that model (sticky presets only) |

A model is out of **one preset of one client** only. A preset is never emptied: a model is not taken out
if fewer than two others would remain. The panel's preset card lists who is out, the reason with its
numbers and when they return; the same line is in the log.

## clients[]

A client is one app that calls xellter. It owns its kenari keys, one purpose and at most one preset
(any number per category, ADR 0045).

| key | meaning |
|---|---|
| `name` | `[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}`, unique |
| `enabled` | a disabled client authenticates as 403 |
| `purpose` | `general` \| `coding` \| `agentic` \| `vision` \| `bulk`; empty means `general`. Changes how the **text** preset is scored, never which models are in it (ADR 0018) |
| `key_hash` | sha256 hex of the xellter key the app uses; created by `xellter client add` or the panel. Never the key itself |
| `key_hint` | last four characters of that key, for display |
| `keys[]` | the client's kenari API keys, see below |
| `presets{}` | preset name -> preset, any number per category, see below |
| `note` | free text |

### clients[].keys[]

A kenari key is a name and a secret name. xellter detects the account, the plan, the tier, the limits
and the models a key may call by itself.

| key | meaning |
|---|---|
| `name` | `[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}`, unique inside the client |
| `key_env` | name of the secret holding the value, `UPPER_SNAKE`; must be unique across the whole file. `xellter key add` derives it from client and key name |
| `capability` | the service this key is dedicated to: `search` for the X search endpoint. Empty (the default) means a model key |

A key with a capability serves that service and nothing else (ADR 0024). It is never probed, never
takes part in model routing, and never serves a model call: a pay-as-you-go key must not be billed
for xellter's own curiosity. The panel shows the service next to the key.

The value lives in `data/secrets.env` (0600), never in the YAML.

### clients[].presets[]

Key = the model name the app sends. The name is the owner's own (ADR 0021): letters, digits, dot,
dash and underscore, unique inside the client. The `category` says what the preset serves, and a
client may hold any number of presets of one category (ADR 0045), each with its own pool, optimization and
`sticky` toggle, for example a fast chat pool next to a strong one. Only the name has to differ. The panel also offers
a chat preset called "Voice Conversation" with the fixed name `voice-conversation` (ADR 0038).

| Category | Suggested name | kenari endpoint |
|---|---|---|
| `chat` | `text` | `/v1/chat/completions`, `/v1/responses`, `/v1/messages` |
| `images` | `image` | `/v1/images/*` |
| `videos` | `video` | `/v1/videos` |
| `audio_speech` | `tts` | `/v1/audio/speech` |
| `audio_transcription` | `stt` | `/v1/audio/transcriptions` |
| `music` | `music` | `/v1/music` |
| `embeddings` | `embedding` | `/v1/embeddings` |
| `systemone` | `systemone` | `/v1/systemone`, and the chat paths |

| key | meaning |
|---|---|
| `category` | the kind of model the preset serves; required for a name that is not one of the suggested ones. A config written before ADR 0021 still loads: the old names keep their meaning |
| `optimization` | `cheapest` \| `balanced` \| `best_quality` \| `fastest`; empty means `balanced` |
| `models` | the pool: explicit catalog model ids, no duplicates, no blanks. The optimization only orders what is listed here |
| `sticky` | `true` keeps one model per session for the life of the session (it moves when the model is taken out, or is slow for the session, ADR 0029); `false` routes every turn again. Absent means `true`, so a config written before ADR 0025 keeps the behaviour it had |

Every free model and every model whose promo is running is in the pool of every preset of that
category, whether it is listed here or not (ADR 0022). The added models are the ones the client's
own keys may call; they leave the pool on their own when the promo ends or kenari drops the model.
The panel shows them in their own list on the preset card.

A new preset starts with an empty pool and `balanced`. A model id that leaves kenari's catalog is
reported as `not in the kenari catalog` instead of disappearing from the list.

## Removed sections are refused

The rewrite deleted the ranking and routing machinery. A file that still carries any of it fails to
load with a message naming **ADR 0017** and pointing at `docs/rewrite-plan.md`, because unknown keys
are otherwise ignored and a retired knob would look like it still works.

| Refused | Was |
|---|---|
| `rules` | `free_bonus`, `plan_bonus`, `plan_cost_factor`, `promo_bonus_max`, `promo_min_remaining_hours`, `upcoming_lookahead_hours`, `avoid_sunset_days`, `sticky_minutes`, `stats_window_hours` |
| `resilience` | `max_attempts`, `cooldown_base_s`, `cooldown_max_s`, `breaker_failures`, `breaker_open_s` |
| `rtk` | `enabled`, `min_chars`, `max_chars`, the five filters, `diff_context` — RTK is always on |
| `benchmarks` | owner-typed 0..100 scores — quality is fetched |
| `presets.<name>.weights` | per-preset component weights |
| `presets.<name>.require` | `tool_call`, `vision`, `reasoning` gates |
| `presets.<name>.min_quality` | quality gate |
| `presets.<name>.max_candidates` | list size — `routing.top_models` replaces it |
| `presets.<name>.strategy` | `round_robin` / `priority` — routing is always round-robin |
| `presets.<name>.rr_band` | round-robin band |
| `presets.<name>.mode` | `auto` / `combo` — a preset is a pool plus an optimization |
| `presets.<name>.cost_profile` | reference request — fixed per category |
| `presets.<name>.description` | free text |
| `routing.sticky_session` | the global switch — stickiness is a per-preset toggle now (ADR 0025) |

Client-level `passthrough`, `daily_budget_idr` and `seeded` are **not** refused: they are silently
ignored, so an old file still loads. Being in a preset's pool is the allow list now (ADR 0019), the
per-client budget is gone, and presets are never generated.

## Migrating an old file

```sh
xellter migrate -config xellter.yaml           # prints the new file and a list of manual follow-ups
xellter migrate -config xellter.yaml -write    # keeps the old one as xellter.yaml.pre-rewrite
```

The migration keeps server and kenari settings, every client with its keys, hash, hint and note, and
every preset whose name is one of the seven (name, category and model list are preserved). The
purpose becomes `general` and the optimization `balanced`. It reports every preset left with an empty
pool and every preset dropped because its name is not a fixed one. A preset whose stored `modality`
contradicts its fixed name fails validation, and the command prints that error instead of writing.
Secrets are untouched.

The old global `routing.sticky_session` becomes the per-preset `sticky` flag (ADR 0025): a file that
turned it off gets presets that do not stick, and a file that never said anything keeps the sticky
default.

A pool is only carried over when the old preset listed explicit models (a `combo`); an `auto` preset
becomes an empty pool, so its models must be ticked in the panel before it serves. See "Known gaps" in
`docs/plan.md`.
