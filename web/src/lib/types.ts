/** The shapes the panel API returns. They mirror the Go structs in internal/admin. */

export type Purpose = 'general' | 'coding' | 'agentic' | 'vision' | 'bulk'
export type Preset = 'cheapest' | 'balanced' | 'best_quality' | 'fastest'
export type Category =
  | 'chat'
  | 'images'
  | 'videos'
  | 'audio_speech'
  | 'audio_transcription'
  | 'music'
  | 'systemone'
  | 'embeddings'
  | 'rerank'

export type Option = { value: string; label: string }

export type CategoryOption = { category: Category; name: string; label: string; fixed: boolean }

export type KeyRow = {
  name: string
  hint: string
  has_secret: boolean
  probed: boolean
  unrestricted: boolean
  allowed: number
  blocked: number
  cooldown_until: string
  breaker_until: string
  last_error: string
  last_ok: string
  tier: string
  state: string
  capability: string
  provider: string
}

export type ProviderUsageRow = {
  provider: string
  requests: number
  errors: number
  in_tok: number
  out_tok: number
  cost_usd: number
}

export type ProviderOption = {
  id: string
  type: string
  base_url: string
  models: number
  keys: number
  key_rows?: KeyRow[]
  account_key_configured?: boolean
  supports_account_key?: boolean
  account?: Account
  usage_24h?: ProviderUsageRow
  usage_30d?: ProviderUsageRow
}

export type ProvidersResponse = {
  providers: ProviderOption[]
  types: string[]
  display_currency?: 'USD' | 'IDR'
  usd_idr?: number
}

export type Candidate = {
  model: string
  score: number
  cost_usd: number
  list_cost_usd: number
  billing: string
  bench: number
  bench_source: string
  flags: string[]
  reason: string
}

export type Rejected = { model: string; why: string }

export type Ranking = {
  client: string
  name: string
  category: Category
  preset: Preset
  purpose: Purpose
  candidates: Candidate[]
  rejected: Rejected[]
  unranked: string[]
  reserve: Candidate[]
  computed: string
}

export type NameView = {
  name: string
  category: Category
  label: string
  preset: Preset
  preset_label: string
  models: string[]
  auto_models: string[]
  free_models: string[]
  excluded_models: string[]
  excluded: string[]
  auto_add: boolean
  sticky: boolean
  daily_cap_usd: number
  spent_today_usd: number
  ranking: Ranking | null
  evictions: Record<string, string>
  out_of_service: OutOfService[]
  stats: Record<string, ModelStat>
  history: ModelEvent[]
}

export type ModelStat = {
  model: string
  requests: number
  failed: number
  fail_pct: number
  ttft_p50_ms: number
  ttft_p90_ms: number
}

export type ModelEvent = {
  ts: number
  model: string
  kind: string
  reason: string
  until: number
  strikes: number
}

export type OutOfService = {
  model: string
  reason: string
  kind: string
  since: string
  until: string
  strikes: number
}

export type NameRow = {
  name: string
  category: Category
  label: string
  preset: Preset
  preset_label: string
  pool: number
  serving: number
  top: string
  rejected: number
  unranked: number
}

export type ClientRow = {
  name: string
  enabled: boolean
  purpose: Purpose
  purpose_label: string
  key_hint: string
  note: string
  keys: KeyRow[]
  names: NameRow[]
  requests_24h: number
  errors_24h: number
  cost_24h: number
  rtk_saved_24h: number
}

export type Alert = { level: 'info' | 'warn' | 'bad'; text: string; client?: string }

export type PlanWindow = {
  budget_usd: number
  used_usd: number
  remaining_usd: number
  used_frac: number
  resets_at: string
}

export type Account = {
  name?: string
  provider?: string
  tier?: string
  plan?: string
  plan_source?: string
  quota_key?: string
  windows?: Record<string, PlanWindow>
  estimated_spend?: number[]
  plan_budget?: number[]
  balance_usd?: number
}

export type Overview = {
  status: 'ok' | 'warn' | 'bad'
  uptime_s: number
  alerts: Alert[]
  accounts: Account[]
  providers: ProviderOption[]
  provider_types?: string[]
  display_currency?: 'USD' | 'IDR'
  usd_idr?: number
  account_keys: { provider: string; configured: boolean; env: string }[]
  catalog?: { models: number; degraded: boolean }
  clients: ClientRow[]
}

export type ClientDetail = {
  client: { name: string; enabled: boolean; purpose: Purpose; key_hint: string; note: string }
  row: ClientRow
  names: NameView[]
  purposes: Option[]
  presets: Option[]
  categories: CategoryOption[]
  computed_at: string
  display_currency?: 'USD' | 'IDR'
  usd_idr?: number
  routing: {
    rank_refresh_minutes: number
    top_models: number
    evict_errors: number
    evict_window_minutes: number
    evict_cooldown_minutes: number
    avoid_sunset_days: number
  }
}

export type CatalogMix = { known: boolean; requests: number; avg_in_tok?: number; avg_out_tok?: number; cached_share?: number }

export type CatalogRow = {
  id: string
  owner: string
  endpoint: string
  context: number
  modalities: string
  tool_call: boolean
  free: boolean
  billing: string
  callable: boolean
  in_usd: number
  out_usd: number
  cache_read_usd: number
  cache_write_usd: number
  has_cache_write: boolean
  lines?: { unit: string; variant: string; usd: number }[]
  ref_cost_usd: number
  ref_cost_known: boolean
  promo_off: number
  promo_ends?: string
  sunset_at?: string
  subscriber_only: boolean
  provider: string
  mix_cost_usd: number
  mix_cost_known: boolean
  reasoning: boolean
  effort_levels?: string[]
  effort_toggle?: boolean
  effort_refused?: string[]
}

export type Saving = {
  model: string
  baseline_usd: number
  saved_usd: number
  saved_pct: number
  rtk_usd: number
}

export type CompareModel = { id: string; found: boolean; in_usd: number; out_usd: number; cached_usd: number; kinds: string[] }

export type UsageRow = {
  savings?: Saving[]
  label: string
  key: string
  client: string
  preset: string
  requests: number
  errors: number
  in_tok: number
  out_tok: number
  cached_tok: number
  rtk_saved: number
  cost_usd: number
  p99_latency_ms?: number
  billing?: string
  removed?: boolean
}

export type UsageSeriesPoint = {
  bucket: string
  requests: number
  errors: number
  cost_usd: number
  rtk_saved: number
}

export type UsageCall = {
  ts: number
  client: string
  preset: string
  model: string
  ok: boolean
  status: number
  in_tok: number
  out_tok: number
  cached_tok: number
  rtk_saved: number
  cost_usd: number
  latency_ms?: number
}

export type Usage = {
  level: 'client' | 'preset' | 'model'
  display_currency?: 'USD' | 'IDR'
  usd_idr?: number
  rows: UsageRow[]
  calls: UsageCall[]
  totals: {
    requests?: number
    errors?: number
    in_tok?: number
    out_tok?: number
    rtk_saved?: number
    cost_usd?: number
    savings?: Saving[]
  }
  compare?: CompareModel[]
  series: UsageSeriesPoint[]
  search?: {
    calls: number
    ok: number
    failed: number
    retries: number
    cost_usd: number
    avg_ms: number
    model: string
    last_ts: number
  }
  account_strip?: {
    configured: boolean
    account?: { provider?: string; plan?: string; plan_source?: string; balance_usd?: number }
    windows?: { label: string; used_usd: number; budget_usd: number; resets_at: string }[]
    balance_move?: { spent_usd: number; topped_up_usd: number; samples: number; covered_s: number; payg_catalog_usd: number }
  }
}

export type ConfigFile = {
  config: Record<string, unknown>
  yaml: string
  history: string[]
}

export type SessionInfo = {
  session: {
    preset?: string
    requests: number
    errors: number
    in_tok: number
    out_tok: number
    cached_tok: number
    cost_usd: number
    models?: string[]
  }
  pins: Record<string, { model: string; live_for_s: number }>
}
