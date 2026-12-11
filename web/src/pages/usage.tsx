import * as React from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { AlertTriangle, ArrowLeft, Coins, PiggyBank, RefreshCw, Search, Share2, Wallet, X, Zap } from 'lucide-react'
import { api } from '@/lib/api'
import type { DailyCapStatus, Saving, Usage, UsageCall } from '@/lib/types'
import { localTime, money, ms, num, secs } from '@/lib/format'
import { shareStory } from '@/lib/share-story'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Card, CardHeader, CardTitle } from '@/components/ui/card'
import { Switch } from '@/components/ui/switch'
import { Table, TBody, TD, TH, THead, TR, Empty } from '@/components/ui/table'
import { Stat, StatRow } from '@/components/stat'
import { Page } from '@/components/shell'
import { useToast } from '@/components/ui/toast'
import { BillingBadge } from '@/components/billing-badge'

const AUTO_REFRESH_KEY = 'xl-usage-autorefresh'
const AUTO_INTERVAL_KEY = 'xl-usage-interval-s'
const DEFAULT_INTERVAL_S = 10
const MIN_INTERVAL_S = 1
const MAX_INTERVAL_S = 3600

function readSavedAuto(): boolean {
  const v = localStorage.getItem(AUTO_REFRESH_KEY)
  return v === null ? true : v === '1'
}

function readSavedInterval(): number {
  const n = Number(localStorage.getItem(AUTO_INTERVAL_KEY))
  if (!Number.isFinite(n) || n < MIN_INTERVAL_S) return DEFAULT_INTERVAL_S
  return Math.min(MAX_INTERVAL_S, Math.round(n))
}

/**
 * Usage is a drill-down: all clients, then one client, then its presets, then
 * the models inside a preset. Every level is a link.
 */
export function UsagePage() {
  const [params, setParams] = useSearchParams()
  const [data, setData] = React.useState<Usage | null>(null)
  const nav = useNavigate()
  const toast = useToast()

  const client = params.get('client') ?? ''
  const preset = params.get('preset') ?? ''
  const window = params.get('window') ?? '24h'
  const compare = params.get('compare') ?? ''
  // the model whose saving the table column shows
  const [col, setCol] = React.useState('')
  const [autoRefresh, setAutoRefresh] = React.useState<boolean>(readSavedAuto)
  const [intervalSec, setIntervalSec] = React.useState<number>(readSavedInterval)
  const [intervalText, setIntervalText] = React.useState<string>(() => String(readSavedInterval()))
  const [refreshing, setRefreshing] = React.useState(false)
  const inFlight = React.useRef(false)

  const load = React.useCallback(async (silent = false) => {
    if (inFlight.current) return
    inFlight.current = true
    if (!silent) setRefreshing(true)
    try {
      const qs = new URLSearchParams({ window })
      if (client) qs.set('client', client)
      if (preset) qs.set('preset', preset)
      if (compare) qs.set('compare', compare)
      const res = await api<Usage>('usage/drill?' + qs)
      setData(res)
    } catch (e) {
      if (!silent) toast.push((e as Error).message, 'bad')
    } finally {
      inFlight.current = false
      if (!silent) setRefreshing(false)
    }
  }, [client, preset, window, compare, toast])

  React.useEffect(() => {
    void load(false)
  }, [load])

  React.useEffect(() => {
    localStorage.setItem(AUTO_REFRESH_KEY, autoRefresh ? '1' : '0')
  }, [autoRefresh])

  React.useEffect(() => {
    localStorage.setItem(AUTO_INTERVAL_KEY, String(intervalSec))
  }, [intervalSec])

  React.useEffect(() => {
    if (!autoRefresh) return
    const id = setInterval(() => {
      if (!document.hidden) void load(true)
    }, intervalSec * 1000)
    return () => clearInterval(id)
  }, [autoRefresh, intervalSec, load])

  const at = (patch: { client?: string; preset?: string }) => {
    const next = new URLSearchParams({ window })
    if (compare) next.set('compare', compare)
    const c = patch.client === undefined ? client : patch.client
    const p = patch.preset === undefined ? preset : patch.preset
    if (c) next.set('client', c)
    if (p) next.set('preset', p)
    return `/usage?${next}`
  }

  const level = data?.level ?? 'client'
  const ids = (data?.compare ?? []).map((m) => m.id)
  const colModel = ids.includes(col) ? col : ids[0] ?? ''
  const setCompare = (next: string[]) => {
    const n = new URLSearchParams(params)
    n.set('compare', next.join(','))
    setParams(n)
  }
  const totals = data?.totals ?? {}

  return (
    <Page
      title="Usage"
      subtitle={
        <>
          {window === '30d' ? 'Last 30 days' : 'Last 24 hours'}
          {client && ` · ${client}`}
          {preset && ` / ${preset}`}
        </>
      }
      actions={
        <>
          <div className="inline-flex items-center gap-2 rounded-md border border-border bg-surface px-2.5 py-1 text-xs">
            <label className="inline-flex cursor-pointer items-center gap-1.5 text-text-secondary">
              <Switch
                checked={autoRefresh}
                onCheckedChange={setAutoRefresh}
                aria-label="Auto refresh"
              />
              <span>Auto</span>
            </label>
            <div className="inline-flex items-center gap-1 border-l border-border pl-2">
              <input
                type="number"
                min={MIN_INTERVAL_S}
                max={MAX_INTERVAL_S}
                step={1}
                inputMode="numeric"
                value={intervalText}
                aria-label="Auto refresh interval in seconds"
                onChange={(e) => {
                  const v = e.target.value
                  setIntervalText(v)
                  const parsed = Math.round(Number(v))
                  if (Number.isFinite(parsed) && parsed >= MIN_INTERVAL_S && parsed <= MAX_INTERVAL_S) {
                    setIntervalSec(parsed)
                  }
                }}
                onBlur={() => {
                  const parsed = Math.round(Number(intervalText))
                  const clamped = Number.isFinite(parsed)
                    ? Math.min(MAX_INTERVAL_S, Math.max(MIN_INTERVAL_S, parsed))
                    : DEFAULT_INTERVAL_S
                  setIntervalSec(clamped)
                  setIntervalText(String(clamped))
                }}
                className="h-6 w-12 rounded-sm border border-border bg-canvas px-1.5 text-right tabular text-xs text-text focus:border-primary focus:outline-none"
              />
              <span className="text-text-muted">s</span>
            </div>
            <button
              type="button"
              onClick={() => void load(false)}
              disabled={refreshing}
              title="Refresh now"
              aria-label="Refresh now"
              className="rounded-sm p-0.5 text-text-muted transition-colors hover:text-text disabled:opacity-50"
            >
              <RefreshCw className={`size-3.5 ${refreshing ? 'animate-spin' : ''}`} />
            </button>
          </div>
          <div className="inline-flex rounded-md border border-border p-0.5">
            {(['24h', '30d'] as const).map((w) => (
              <button
                key={w}
                onClick={() => {
                  const n = new URLSearchParams({ window: w })
                  if (client) n.set('client', client)
                  if (preset) n.set('preset', preset)
                  if (compare) n.set('compare', compare)
                  setParams(n)
                }}
                className={
                  window === w
                    ? 'rounded-sm bg-surface px-2.5 py-1 text-xs font-medium text-text shadow-xs'
                    : 'rounded-sm px-2.5 py-1 text-xs text-text-secondary transition-colors hover:text-text'
                }
              >
                {w === '24h' ? '24 h' : '30 d'}
              </button>
            ))}
          </div>
          {level !== 'client' && (
            <Button
              variant="outline"
              size="sm"
              onClick={() => nav(at(level === 'model' ? { preset: '' } : { client: '', preset: '' }))}
            >
              <ArrowLeft />
              Back
            </Button>
          )}
        </>
      }
    >
      <DailyCapBanner
        caps={data?.daily_caps ?? []}
        level={level}
        onOpen={(c, p) => nav(at({ client: c, preset: p }))}
      />

      <StatRow>
        <Stat
          icon={Zap}
          tone="primary"
          value={num(totals.requests)}
          label={`requests · ${num(totals.in_tok)} in / ${num(totals.out_tok)} out tokens`}
        />
        <Stat
          icon={AlertTriangle}
          tone={totals.errors ? 'warning' : 'success'}
          value={totals.requests ? ((totals.errors ?? 0) / totals.requests * 100).toFixed(1) + '%' : '0%'}
          label={`failed (${num(totals.errors)} of ${num(totals.requests)})`}
        />
        <Stat
          icon={Wallet}
          tone="success"
          value={num(Math.round((totals.rtk_saved ?? 0) / 1000)) + ' k'}
          label="characters saved by RTK"
        />
        <Stat
          icon={Coins}
          tone="accent"
          value={money(totals.cost_usd)}
          label="estimated spend (USD)"
        />
      </StatRow>

      <SavingsCard data={data} ids={ids} setCompare={setCompare} col={colModel} setCol={setCol} windowLabel={window === '30d' ? 'Last 30 days' : 'Last 24 hours'} />

      <Card className="mt-4">
        <CardHeader>
          <CardTitle>
            {level === 'client' ? 'Clients' : level === 'preset' ? `Model names of ${client}` : `Models in ${preset}`}
          </CardTitle>
        </CardHeader>
        {(!data || data.rows.length === 0) ? (
          <Empty>No traffic in this period.</Empty>
        ) : (
          <Table>
            <THead>
              <TR>
                <TH>Name</TH>
                <TH className="text-right">Requests</TH>
                <TH className="text-right">Errors</TH>
                <TH className="text-right">Tokens in / out</TH>
                <TH className="text-right">Cache hit</TH>
                <TH className="text-right">RTK saved</TH>
                <TH className="text-right whitespace-nowrap" title="99th percentile of the answered calls' total time">P99 time</TH>
                <TH className="text-right">List cost</TH>
                {colModel && <TH className="text-right whitespace-nowrap">Saved vs {colModel}</TH>}
              </TR>
            </THead>
            <TBody>
              {data.rows.map((r, i) => {
                const drill =
                  level === 'client'
                    ? () => nav(at({ client: r.client || r.key, preset: '' }))
                    : level === 'preset'
                      ? () => nav(at({ preset: r.preset || r.key }))
                      : null
                return (
                  <TR key={i} clickable={!!drill && !r.removed} onClick={drill && !r.removed ? drill : undefined}>
                    <TD>
                      <span className="flex items-center gap-2">
                        <span className={r.removed ? 'mono text-text-muted line-through' : 'mono'}>
                          {r.label || r.key}
                        </span>
                        {r.billing && <BillingBadge billing={r.billing} />}
                        {r.removed && <Badge tone="neutral">no longer a client</Badge>}
                        {level === 'client' && r.cap_status === 'reached' && (
                          <Badge tone="danger">daily cap reached</Badge>
                        )}
                        {level === 'client' && r.cap_status === 'approaching' && (
                          <Badge tone="warning">approaching daily cap</Badge>
                        )}
                        {level === 'preset' && r.daily_cap_usd != null && r.daily_cap_usd > 0 && (
                          r.cap_status === 'reached' ? (
                            <Badge tone="danger" title={`${money(r.spent_today_usd)} of ${money(r.daily_cap_usd)} spent today`}>
                              daily cap reached · {money(r.spent_today_usd)} / {money(r.daily_cap_usd)}
                            </Badge>
                          ) : r.cap_status === 'approaching' ? (
                            <Badge tone="warning" title={`${money(r.spent_today_usd)} of ${money(r.daily_cap_usd)} spent today`}>
                              approaching cap · {Math.round(((r.spent_today_usd ?? 0) / r.daily_cap_usd) * 100)}% ({money(r.spent_today_usd)} / {money(r.daily_cap_usd)})
                            </Badge>
                          ) : (
                            <span className="tabular text-xs text-text-muted">
                              {money(r.spent_today_usd)} / {money(r.daily_cap_usd)} today
                            </span>
                          )
                        )}
                      </span>
                    </TD>
                    <TD className="tabular text-right">{num(r.requests)}</TD>
                    <TD className={r.errors ? 'tabular text-right text-danger-text' : 'tabular text-right text-text-muted'}>
                      {num(r.errors)}
                    </TD>
                    <TD className="tabular text-right whitespace-nowrap">
                      {num(r.in_tok)} / {num(r.out_tok)}
                    </TD>
                    <TD className="tabular text-right text-text-muted">
                      {r.in_tok > 0 ? ((r.cached_tok / r.in_tok) * 100).toFixed(0) + '%' : '—'}
                    </TD>
                    <TD className="tabular text-right text-text-muted">{num(r.rtk_saved)}</TD>
                    <TD className="tabular text-right whitespace-nowrap">{ms(r.p99_latency_ms)}</TD>
                    <TD className="tabular text-right whitespace-nowrap">{money(r.cost_usd)}</TD>
                    {colModel && <SavedCell s={r.savings?.find((x) => x.model === colModel)} />}
                  </TR>
                )
              })}
            </TBody>
          </Table>
        )}
      </Card>

      {data?.search && <SearchCard s={data.search} />}

      <CallsCard calls={data?.calls ?? []} level={level} resetKey={`${window}:${client}:${preset}`} />
    </Page>
  )
}

function DailyCapBanner({
  caps,
  level,
  onOpen,
}: {
  caps: DailyCapStatus[]
  level: 'client' | 'preset' | 'model'
  onOpen: (client: string, preset: string) => void
}) {
  // At client/preset levels, surface presets that are approaching (>= 80%) or at their daily cap.
  // At model level (inside one client/preset), always show the preset's daily cap meter if one is set.
  const shown = level === 'model' ? caps : caps.filter((c) => c.status === 'reached' || c.status === 'approaching')
  if (shown.length === 0) return null

  return (
    <div className="mb-4 space-y-2">
      {shown.map((c) => {
        const pct = Math.round(c.pct)
        const tone =
          c.status === 'reached'
            ? 'border-danger/30 bg-danger-soft text-danger-text'
            : c.status === 'approaching'
              ? 'border-warning/30 bg-warning-soft text-warning-text'
              : 'border-border bg-surface text-text-secondary'
        const barTone =
          c.status === 'reached' ? 'bg-danger' : c.status === 'approaching' ? 'bg-warning' : 'bg-primary'
        return (
          <div key={`${c.client}/${c.preset}`} className={`flex flex-wrap items-center gap-3 rounded-lg border px-4 py-3 text-sm ${tone}`}>
            <AlertTriangle className="size-4 shrink-0" />
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
                <span className="mono font-medium">{c.client} / {c.preset}</span>
                <span>
                  {c.status === 'reached'
                    ? `reached its daily cap — ${money(c.spent_today_usd)} of ${money(c.daily_cap_usd)} (${pct}%) spent today. Serving resumes at midnight.`
                    : c.status === 'approaching'
                      ? `is approaching its daily cap — ${money(c.spent_today_usd)} of ${money(c.daily_cap_usd)} (${pct}%) spent today.`
                      : `daily cap: ${money(c.spent_today_usd)} of ${money(c.daily_cap_usd)} (${pct}%) spent today.`}
                </span>
              </div>
              <div className="mt-1.5 h-1.5 w-full max-w-xs overflow-hidden rounded-full bg-border/60">
                <div className={`h-full rounded-full ${barTone}`} style={{ width: `${Math.min(100, Math.max(0, c.pct))}%` }} />
              </div>
            </div>
            {level !== 'model' && (
              <Button variant="ghost" size="sm" onClick={() => onOpen(c.client, c.preset)}>
                Open
              </Button>
            )}
          </div>
        )
      })}
    </div>
  )
}

const PAGE_SIZE = 10

/** CallsCard is the trace of the newest 100 model calls of this level, ten to a page. */
function CallsCard({
  calls,
  level,
  resetKey,
}: {
  calls: UsageCall[]
  level: 'client' | 'preset' | 'model'
  resetKey: string
}) {
  const [page, setPage] = React.useState(0)
  const pages = Math.max(1, Math.ceil(calls.length / PAGE_SIZE))
  // a new window or level brings a new list: start again from the newest (keep page across auto-refresh)
  React.useEffect(() => setPage(0), [resetKey])
  const safePage = Math.min(page, pages - 1)
  const shown = calls.slice(safePage * PAGE_SIZE, (safePage + 1) * PAGE_SIZE)
  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle>Recent calls</CardTitle>
        <span className="text-xs text-text-muted">Local time · newest {calls.length} of at most 100</span>
      </CardHeader>
      {calls.length === 0 ? (
        <Empty>No calls in this period.</Empty>
      ) : (
        <>
          <Table>
            <THead>
              <TR>
                {level === 'client' && <TH>Client</TH>}
                {level === 'preset' && <TH>Model name</TH>}
                <TH>Model</TH>
                <TH>Time</TH>
                <TH>Result</TH>
                <TH className="text-right">Tokens in / out</TH>
                <TH className="text-right">Cache hit</TH>
                <TH className="text-right">RTK saved</TH>
                <TH className="text-right whitespace-nowrap">Time</TH>
                <TH className="text-right">List cost</TH>
              </TR>
            </THead>
            <TBody>
              {shown.map((c, i) => (
                <TR key={i}>
                  {level === 'client' && <TD className="mono">{c.client || '—'}</TD>}
                  {level === 'preset' && <TD className="mono">{c.preset || '—'}</TD>}
                  <TD className="mono">{c.model || '—'}</TD>
                  <TD className="tabular whitespace-nowrap text-text-muted">{localTime(c.ts)}</TD>
                  <TD>
                    <Badge tone={c.ok ? 'success' : 'danger'}>{c.ok ? 'success' : `error${c.status ? ' ' + c.status : ''}`}</Badge>
                  </TD>
                  <TD className="tabular whitespace-nowrap text-right">
                    {num(c.in_tok)} / {num(c.out_tok)}
                  </TD>
                  <TD className="tabular text-right text-text-muted">
                    {c.in_tok > 0 ? ((c.cached_tok / c.in_tok) * 100).toFixed(0) + '%' : '—'}
                  </TD>
                  <TD className="tabular text-right text-text-muted">{num(c.rtk_saved)}</TD>
                  <TD className="tabular whitespace-nowrap text-right">{ms(c.latency_ms)}</TD>
                  <TD className="tabular whitespace-nowrap text-right">{money(c.cost_usd)}</TD>
                </TR>
              ))}
            </TBody>
          </Table>
          {pages > 1 && (
            <div className="flex items-center justify-between border-t border-border-subtle px-4 py-2 text-xs text-text-muted">
              <span>
                Page {safePage + 1} of {pages}
              </span>
              <span className="flex gap-2">
                <Button variant="outline" size="sm" disabled={safePage === 0} onClick={() => setPage(safePage - 1)}>
                  Previous
                </Button>
                <Button variant="outline" size="sm" disabled={safePage >= pages - 1} onClick={() => setPage(safePage + 1)}>
                  Next
                </Button>
              </span>
            </div>
          )}
        </>
      )}
    </Card>
  )
}

/**
 * SearchCard is the X search service. It is not a model and has no tokens: it is
 * billed per answer, and upstream 503 ("no usable answer") is retried for
 * free, so a failure here is a call that gave up and cost nothing.
 */
function SearchCard({ s }: { s: NonNullable<Usage['search']> }) {
  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle>X search</CardTitle>
        <span className="text-xs text-text-muted">billed per answer</span>
      </CardHeader>
      <div className="grid grid-cols-2 gap-x-6 gap-y-3 px-4 pb-4 text-sm lg:grid-cols-6">
        <Fact label="Calls" value={num(s.calls)} />
        <Fact label="Answered (charged)" value={num(s.ok)} />
        <Fact label="Gave up (free)" value={num(s.failed)} tone={s.failed ? 'danger' : undefined} />
        <Fact label="Free retries" value={num(s.retries)} />
        <Fact label="Average answer" value={s.ok ? secs(s.avg_ms) : '—'} />
        <Fact label="Spent" value={money(s.cost_usd)} />
      </div>
      <div className="border-t border-border-subtle px-4 py-2 text-xs text-text-muted">
        Model: {s.model ? <span className="mono text-text">{s.model}</span> : 'not reported'}
      </div>
    </Card>
  )
}

function Fact({ label, value, tone }: { label: string; value: string; tone?: 'danger' }) {
  return (
    <div>
      <div className="text-xs text-text-muted">{label}</div>
      <div className={tone === 'danger' ? 'tabular text-danger-text' : 'tabular'}>{value}</div>
    </div>
  )
}

const KIND_NAMES: Record<string, string> = {
  tokens: 'text',
  systemone: 'System One',
  image: 'images',
  second: 'seconds',
  '1k_chars': 'speech',
  song: 'music',
}

/** kindsLabel names what a model is compared on: text, images, speech and so on. */
function kindsLabel(kinds?: string[]): string {
  return (kinds ?? []).map((k) => KIND_NAMES[k] ?? k).join(' · ')
}

function SavedCell({ s }: { s?: Saving }) {
  if (!s || s.baseline_usd <= 0) return <TD className="tabular text-right text-text-muted">—</TD>
  return (
    <TD className={`tabular whitespace-nowrap text-right ${s.saved_usd < 0 ? 'text-danger-text' : 'text-success-text'}`}>
      {money(s.saved_usd)} · {s.saved_pct.toFixed(0)}%
    </TD>
  )
}

/**
 * SavingsCard answers "what would this have cost on a popular model, without
 * RTK?" for the level being shown. The first models come from usage.compare_models
 * in the config file; any other model, text or not, can be added here and is kept in the link.
 */
function SavingsCard({
  data,
  ids,
  setCompare,
  col,
  setCol,
  windowLabel,
}: {
  data: Usage | null
  ids: string[]
  setCompare: (next: string[]) => void
  col: string
  setCol: (id: string) => void
  windowLabel: string
}) {
  const toast = useToast()
  const [options, setOptions] = React.useState<PickerModel[]>([])
  React.useEffect(() => {
    api<{ models: PickerModel[] }>('catalog/models')
      .then((r) => setOptions(r.models ?? []))
      .catch(() => setOptions([]))
  }, [])
  const sv = data?.totals.savings ?? []
  const missing = options.filter((o) => !ids.includes(o.id))
  // the story shows the first three models of the table that can be compared
  const storyRows = ids
    .filter((id) => data?.compare?.find((m) => m.id === id)?.found)
    .map((id) => sv.find((x) => x.model === id))
    .filter((x): x is Saving => !!x)
    .slice(0, 3)
  const share = async () => {
    try {
      const r = await shareStory({ rows: storyRows, windowLabel })
      if (r === 'downloaded') toast.push('Story image saved. Post it from your gallery.', 'ok')
    } catch (e) {
      toast.push(e instanceof Error ? e.message : 'could not share', 'bad')
    }
  }
  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle>
          <span className="flex items-center gap-2">
            <PiggyBank className="size-4" /> Estimated saved cost
          </span>
        </CardTitle>
        <span className="flex items-center gap-3">
          <span className="hidden text-xs text-text-muted sm:inline">vs the same traffic on a popular model, without RTK</span>
          <Button variant="outline" size="sm" disabled={storyRows.length === 0} onClick={share}>
            <Share2 />
            Share to story
          </Button>
        </span>
      </CardHeader>
      {ids.length === 0 || !data ? (
        <Empty>No model to compare with.</Empty>
      ) : (
        <Table>
          <THead>
            <TR>
              <TH>Compared with</TH>
              <TH className="text-right">Would have cost</TH>
              <TH className="text-right">Saved</TH>
              <TH className="text-right">Saved %</TH>
              <TH className="text-right">of which RTK</TH>
              <TH />
            </TR>
          </THead>
          <TBody>
            {ids.map((id) => {
              const s = sv.find((x) => x.model === id)
              const known = data.compare?.find((m) => m.id === id)?.found
              return (
                <TR key={id} clickable onClick={() => setCol(id)}>
                  <TD>
                    <span className="flex items-center gap-2">
                      <span className="mono">{id}</span>
                      {id === col && <Badge tone="neutral">shown in the column below</Badge>}
                      {!known && <Badge tone="warning">cannot be compared</Badge>}
                      {known && <span className="text-xs text-text-muted">{kindsLabel(data.compare?.find((m) => m.id === id)?.kinds)}</span>}
                    </span>
                  </TD>
                  <TD className="tabular text-right">{known && s ? money(s.baseline_usd) : '—'}</TD>
                  <TD className={`tabular text-right ${s && s.saved_usd < 0 ? 'text-danger-text' : 'text-success-text'}`}>
                    {known && s ? money(s.saved_usd) : '—'}
                  </TD>
                  <TD className="tabular text-right">{known && s && s.baseline_usd > 0 ? s.saved_pct.toFixed(1) + '%' : '—'}</TD>
                  <TD className="tabular text-right text-text-muted">{known && s ? money(s.rtk_usd) : '—'}</TD>
                  <TD className="text-right">
                    <button
                      aria-label={`Stop comparing with ${id}`}
                      className="text-text-muted hover:text-text"
                      onClick={(e) => {
                        e.stopPropagation()
                        setCompare(ids.filter((x) => x !== id))
                      }}
                    >
                      <X className="size-4" />
                    </button>
                  </TD>
                </TR>
              )
            })}
          </TBody>
        </Table>
      )}
      <div className="flex flex-col gap-2 border-t border-border-subtle px-4 py-3 sm:flex-row sm:items-center">
        <ModelPicker options={missing} onPick={(id) => setCompare([...ids, id])} />
        <span className="text-xs text-text-muted">
          Defaults come from usage.compare_models in the Config file. RTK tokens count at 4 characters each.
          Media is priced on the units made; older image, music and transcription calls count as 1 image, 1 song and
          60 s, and older speech and video are not priced. A model is judged only on the kinds of work it can do.
        </span>
      </div>
    </Card>
  )
}

type PickerModel = {
  id: string
  endpoint: string
  free?: boolean
  in_usd?: number
  out_usd?: number
  lines?: { unit: string; usd: number }[]
}

const ENDPOINT_NAMES: Record<string, string> = {
  chat: 'Text',
  systemone: 'System One',
  images: 'Images',
  videos: 'Video',
  audio_speech: 'Speech',
  audio_transcription: 'Transcription',
  music: 'Music',
  embeddings: 'Embeddings',
  rerank: 'Rerank',
}
const UNIT_NAMES: Record<string, string> = { image: 'image', second: 's', '1k_chars': '1k chars', song: 'song', request: 'req' }

function priceHint(m: PickerModel): string {
  if (m.free) return 'free'
  if (m.in_usd && !m.out_usd) return `${money(m.in_usd)} per 1M`
  if (m.in_usd || m.out_usd) return `${money(m.in_usd)} / ${money(m.out_usd)} per 1M`
  const l = [...(m.lines ?? [])].sort((a, b) => a.usd - b.usd)[0]
  return l ? `from ${money(l.usd)} / ${UNIT_NAMES[l.unit] ?? l.unit}` : ''
}

/** ModelPicker is a search box with a list under it: type part of a name to filter, arrows and Enter or a tap to pick. */
function ModelPicker({ options, onPick }: { options: PickerModel[]; onPick: (id: string) => void }) {
  const [q, setQ] = React.useState('')
  const [open, setOpen] = React.useState(false)
  const [hot, setHot] = React.useState(0)
  const box = React.useRef<HTMLDivElement>(null)

  const shown = React.useMemo(() => {
    const words = q.toLowerCase().split(/\s+/).filter(Boolean)
    return options.filter((m) => {
      const hay = (m.id + ' ' + (ENDPOINT_NAMES[m.endpoint] ?? m.endpoint)).toLowerCase()
      return words.every((w) => hay.includes(w))
    })
  }, [options, q])

  React.useEffect(() => setHot(0), [q])
  React.useEffect(() => {
    const away = (e: MouseEvent) => {
      if (box.current && !box.current.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('mousedown', away)
    return () => document.removeEventListener('mousedown', away)
  }, [])

  const pick = (id: string) => {
    onPick(id)
    setQ('')
    setOpen(false)
  }
  // group by kind of model, text first, keeping the filtered order inside a group
  const order = Object.keys(ENDPOINT_NAMES)
  const groups = order
    .map((ep) => ({ ep, items: shown.filter((m) => m.endpoint === ep) }))
    .concat([{ ep: 'other', items: shown.filter((m) => !order.includes(m.endpoint)) }])
    .filter((g) => g.items.length > 0)
  const flat = groups.flatMap((g) => g.items)

  return (
    <div ref={box} className="relative w-full sm:w-80">
      <Search className="pointer-events-none absolute left-2.5 top-2.5 size-4 text-text-muted" />
      <input
        value={q}
        placeholder="Compare with another model…"
        aria-label="Compare with another model"
        role="combobox"
        aria-expanded={open}
        onChange={(e) => {
          setQ(e.target.value)
          setOpen(true)
        }}
        onFocus={() => setOpen(true)}
        onKeyDown={(e) => {
          if (e.key === 'Escape') setOpen(false)
          else if (e.key === 'ArrowDown') {
            e.preventDefault()
            setOpen(true)
            setHot((h) => Math.min(h + 1, flat.length - 1))
          } else if (e.key === 'ArrowUp') {
            e.preventDefault()
            setHot((h) => Math.max(h - 1, 0))
          } else if (e.key === 'Enter' && open && flat[hot]) {
            e.preventDefault()
            pick(flat[hot].id)
          }
        }}
        className="h-9 w-full rounded-md border border-border bg-surface pl-8 pr-3 text-sm text-text placeholder:text-text-muted transition-colors hover:border-border-strong focus:border-primary focus:outline-none focus:ring-3 focus:ring-primary/20"
      />
      {open && (
        <div
          role="listbox"
          className="absolute left-0 right-0 z-20 mt-1 max-h-72 overflow-y-auto rounded-md border border-border bg-surface py-1 shadow-lg"
        >
          {flat.length === 0 && <div className="px-3 py-2 text-sm text-text-muted">No model matches “{q}”.</div>}
          {groups.map((g) => (
            <div key={g.ep}>
              <div className="px-3 pb-1 pt-2 text-[11px] font-medium uppercase tracking-wide text-text-muted">
                {ENDPOINT_NAMES[g.ep] ?? 'Other'}
              </div>
              {g.items.map((m) => {
                const i = flat.indexOf(m)
                return (
                  <button
                    key={m.id}
                    role="option"
                    aria-selected={i === hot}
                    onMouseEnter={() => setHot(i)}
                    onClick={() => pick(m.id)}
                    className={`flex w-full items-baseline justify-between gap-3 px-3 py-1.5 text-left text-sm ${
                      i === hot ? 'bg-surface-hover' : ''
                    }`}
                  >
                    <span className="mono truncate">{m.id}</span>
                    <span className="shrink-0 text-xs text-text-muted">{priceHint(m)}</span>
                  </button>
                )
              })}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
