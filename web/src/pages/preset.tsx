import * as React from 'react'
import { Brain, Check, ChevronDown, Pencil, Search, Trash2 } from 'lucide-react'
import { api } from '@/lib/api'
import type { CatalogMix, CatalogRow, NameView } from '@/lib/types'
import { ctx, money, secs } from '@/lib/format'
import { cn } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Field, Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Table, TBody, TD, TH, THead, TR } from '@/components/ui/table'
import { useToast } from '@/components/ui/toast'
import { BillingBadge } from '@/components/billing-badge'
import { OutHistory, OutOfServiceList } from '@/components/model-health'

const PRESETS = [
  { value: 'cheapest', label: 'Cheapest', help: 'Price only: lowest USD cost per request first (free $0 models lead).' },
  { value: 'balanced', label: 'Balanced', help: 'Half price, half quality from the public leaderboards.' },
  { value: 'best_quality', label: 'Best Quality', help: 'The benchmark of this category only.' },
  { value: 'fastest', label: 'Fastest', help: 'The wait for the first token seen in recent traffic, then price. A model nobody has used yet counts as average.' },
]

const KIND_ICON: Record<string, string> = {
  chat: 'T',
  images: 'I',
  videos: 'V',
  audio_speech: 'S',
  audio_transcription: 'R',
  music: 'M',
  systemone: 'O',
  embeddings: 'E',
  rerank: 'K',
}

/**
 * NameCard is one virtual model name: its name, its routing preset, the models
 * it serves right now, and the pool behind it.
 */
export function NameCard({
  client,
  item,
  onChanged,
}: {
  client: string
  item: NameView
  onChanged: () => void
}) {
  const [preset, setPreset] = React.useState(item.preset)
  const [models, setModels] = React.useState<string[]>(item.models)
  const [sticky, setSticky] = React.useState(item.sticky)
  const [cap, setCap] = React.useState(item.daily_cap_usd ? String(item.daily_cap_usd) : '')
  const [picking, setPicking] = React.useState(false)
  const [renaming, setRenaming] = React.useState(false)
  const toast = useToast()

  const dirty =
    preset !== item.preset ||
    sticky !== item.sticky ||
    (Number(cap) || 0) !== (item.daily_cap_usd || 0) ||
    models.length !== item.models.length ||
    [...models].sort().join('\n') !== [...item.models].sort().join('\n')
  const ranking = item.ranking
  const outNow = new Set((item.out_of_service ?? []).map((o) => o.model))
  const candidates = React.useMemo(() => {
    const top = ranking?.candidates ?? []
    const live = top.filter((c) => !outNow.has(c.model))
    const fill = (ranking?.reserve ?? []).filter((c) => !outNow.has(c.model)).slice(0, top.length - live.length)
    return [...live, ...fill]
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ranking, item.out_of_service])

  React.useEffect(() => {
    setPreset(item.preset)
    setModels(item.models)
    setSticky(item.sticky)
    setCap(item.daily_cap_usd ? String(item.daily_cap_usd) : '')
  }, [item.preset, item.models, item.sticky, item.daily_cap_usd])

  async function save() {
    try {
      await api('names', {
        method: 'POST',
        body: {
          client,
          action: 'save',
          name: item.name,
          category: item.category,
          preset,
          models,
          sticky,
          daily_cap_usd: Math.max(0, Number(cap) || 0),
        },
      })
      toast.push('Model name saved')
      onChanged()
    } catch (e) {
      toast.push((e as Error).message, 'bad')
    }
  }

  async function remove() {
    if (!confirm(`Delete model name “${item.name}” of ${client}? Apps asking for it get an error until you add it again.`))
      return
    try {
      await api('names', { method: 'POST', body: { client, action: 'delete', name: item.name } })
      toast.push('Model name deleted')
      onChanged()
    } catch (e) {
      toast.push((e as Error).message, 'bad')
    }
  }

  return (
    <Card className="flex h-full min-w-0 flex-col">
      <CardHeader className="items-start">
        <div className="flex min-w-0 items-start gap-3">
          <span
            className="flex size-8 shrink-0 items-center justify-center rounded-md bg-primary-soft text-xs font-semibold text-primary-text"
            aria-hidden
          >
            {KIND_ICON[item.category] ?? 'M'}
          </span>
          <div className="min-w-0">
            <CardTitle className="flex items-center gap-2">
              <span className="truncate">{item.name}</span>
              {dirty && <Badge tone="warning">unsaved</Badge>}
            </CardTitle>
            <div className="mt-0.5 text-xs text-text-muted">
              {item.label} · {models.length} in the pool · {candidates.length} serving
            </div>
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <Button variant="ghost" size="icon-sm" title="Rename this model name" onClick={() => setRenaming(true)}>
            <Pencil />
          </Button>
          <Button variant="ghost" size="icon-sm" title="Delete this model name" onClick={remove}>
            <Trash2 />
          </Button>
        </div>
      </CardHeader>

      <CardContent className="flex min-h-0 flex-1 flex-col gap-4">
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="Preset" hint={PRESETS.find((o) => o.value === preset)?.help}>
            <Select
              value={preset}
              onValueChange={(v) => setPreset(v as typeof preset)}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {PRESETS.map((o) => (
                  <SelectItem key={o.value} value={o.value}>
                    {o.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
          <Field label="Pool" hint="Every model you tick is in the pool; the preset only orders it.">
            <div className="flex items-center gap-2">
              <Button variant="outline" size="sm" className="flex-1" onClick={() => setPicking(true)}>
                Choose models
              </Button>
              <Button variant="primary" size="sm" disabled={!dirty} onClick={save}>
                <Check />
                Save
              </Button>
            </div>
          </Field>
        </div>

        {/* One model per session, or a fresh one on every turn. */}
        <div className="flex items-start justify-between gap-4 rounded-md border border-border bg-surface-muted/40 px-3 py-2.5">
          <div className="min-w-0">
            <div className="text-xs font-medium text-text-secondary">Sticky session</div>
            <div className="mt-0.5 text-xs text-text-muted">
              {sticky
                ? 'A session keeps one model for its whole life, so the provider cache stays warm.'
                : 'Every turn is routed again, so the traffic spreads over the whole pool.'}
            </div>
          </div>
          <Switch
            checked={sticky}
            onCheckedChange={setSticky}
            aria-label="Sticky session"
            title={sticky ? 'Sticky session is on' : 'Sticky session is off'}
          />
        </div>

        {/* A daily spend ceiling in USD. Empty is no limit; at the cap the preset answers 429 until midnight. */}
        <div className="flex items-start justify-between gap-4 rounded-md border border-border bg-surface-muted/40 px-3 py-2.5">
          <div className="min-w-0">
            <div className="text-xs font-medium text-text-secondary">Daily cap</div>
            <div className="mt-0.5 text-xs text-text-muted">
              {item.daily_cap_usd > 0
                ? `${money(item.spent_today_usd)} of ${money(item.daily_cap_usd)} spent today. At the cap this model name refuses requests until midnight.`
                : 'No limit. Set a USD amount to stop this model name for the rest of the day once it is spent.'}
            </div>
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            <span className="text-xs text-text-muted">$</span>
            <input
              type="number"
              min={0}
              step={0.5}
              inputMode="decimal"
              value={cap}
              placeholder="No limit"
              onChange={(e) => setCap(e.target.value)}
              aria-label="Daily cap in USD"
              className="h-8 w-28 rounded-md border border-border bg-surface px-2 text-right text-sm"
            />
          </div>
        </div>

        <div>
          <div className="mb-2 text-xs font-semibold tracking-wide text-text-muted uppercase">
            Serving now
          </div>
          {candidates.length === 0 ? (
            <p className="text-sm text-danger-text">Nothing available right now.</p>
          ) : (
            <Table>
              <THead>
                <TR>
                  <TH className="w-8">#</TH>
                  <TH>Model</TH>
                  <TH className="text-right">Score</TH>
                  <TH>Last 24 h</TH>
                  <TH>Why it is here</TH>
                </TR>
              </THead>
              <TBody>
                {candidates.map((c, i) => (
                  <TR key={c.model}>
                    <TD className="tabular text-text-muted">{i + 1}</TD>
                    <TD className="mono">
                      <span className="flex items-center gap-1.5">
                        {c.model}
                        <BillingBadge billing={c.billing} />
                      </span>
                    </TD>
                    <TD className="tabular text-right">{c.score.toFixed(3)}</TD>
                    <TD className="tabular text-xs whitespace-nowrap text-text-muted" data-testid="model-stat">
                      {(() => {
                        const st = item.stats?.[c.model]
                        if (!st) return 'no traffic'
                        return (
                          <span title="Median wait for the first token of the streamed answers, share of failed requests and requests, last 24 hours">
                            <span className="font-medium text-text">{st.ttft_p50_ms ? secs(st.ttft_p50_ms) : 'no stream'}</span>
                            <br />
                            {st.fail_pct}% failed · {st.requests} req
                          </span>
                        )
                      })()}
                    </TD>
                    <TD className="max-w-[12rem] truncate text-xs text-text-muted" title={c.reason}>{c.reason}</TD>
                  </TR>
                ))}
              </TBody>
            </Table>
          )}
        </div>

        <OutOfServiceList items={item.out_of_service} />
        <OutHistory events={item.history} />

        {(ranking?.rejected?.length ?? 0) > 0 && (
          <details className="group">
            <summary className="cursor-pointer list-none text-xs font-semibold tracking-wide text-text-muted uppercase">
              Left out ({ranking?.rejected?.length ?? 0})
            </summary>
            <div className="mt-2 space-y-1.5">
              {groupReasons(ranking?.rejected ?? []).map(([why, models]) => (
                <div key={why} className="flex gap-2 text-xs">
                  <span className="tabular shrink-0 rounded-sm bg-surface-muted px-1.5 py-0.5 text-text-secondary">
                    {models.length}
                  </span>
                  <span className="text-text-secondary">{why}</span>
                </div>
              ))}
            </div>
          </details>
        )}
      </CardContent>

      {picking && (
        <ModelPicker
          client={client}
          item={item}
          selected={models}
          onClose={() => setPicking(false)}
          onSave={(next) => {
            setModels(next)
            setPicking(false)
          }}
        />
      )}

      {renaming && (
        <RenameNameDialog
          client={client}
          name={item.name}
          onClose={() => setRenaming(false)}
          onDone={async (newName) => {
            setRenaming(false)
            toast.push('Model name renamed')
            await onChanged()
            return newName
          }}
        />
      )}
    </Card>
  )
}

/** ModelPicker is the catalog as a checklist: the family, then the models. */
function ModelPicker({
  client,
  item,
  selected,
  onClose,
  onSave,
}: {
  client: string
  item: NameView
  selected: string[]
  onClose: () => void
  onSave: (models: string[]) => void
}) {
  const [rows, setRows] = React.useState<CatalogRow[] | null>(null)
  const [mix, setMix] = React.useState<CatalogMix | null>(null)
  const [draft, setDraft] = React.useState<string[]>(selected)
  const isOn = (id: string) => draft.includes(id)
  const setMany = (ids: string[], on: boolean) => {
    setDraft((d) => {
      const rest = d.filter((x) => !ids.includes(x))
      return on ? [...rest, ...ids] : rest
    })
  }
  const [query, setQuery] = React.useState('')
  const [sort, setSort] = React.useState('default')
  const [billingF, setBillingF] = React.useState('all')
  const [thinkF, setThinkF] = React.useState('all')
  const [providerF, setProviderF] = React.useState('all')
  const [compatF, setCompatF] = React.useState<string[]>([])
  const [open, setOpen] = React.useState<Record<string, boolean>>({})
  const toast = useToast()

  React.useEffect(() => {
    api<{ models: CatalogRow[]; mix?: CatalogMix }>(
      `catalog/models?client=${encodeURIComponent(client)}&category=${encodeURIComponent(item.category)}`,
    )
      .then((r) => {
        setRows(r.models)
        setMix(r.mix?.known ? r.mix : null)
      })
      .catch((e) => toast.push(e.message, 'bad'))
  }, [client, item.category, toast])

  const families = React.useMemo(() => {
    const map = new Map<string, CatalogRow[]>()
    const q = query.trim().toLowerCase()
    for (const m of rows ?? []) {
      if (
        q &&
        !m.id.toLowerCase().includes(q) &&
        !(m.provider || '').toLowerCase().includes(q) &&
        !(m.owner || '').toLowerCase().includes(q)
      )
        continue
      if (!matchBilling(m, billingF) || !matchThinking(m, thinkF) || !matchProvider(m, providerF) || !matchCompat(m, compatF))
        continue
      const list = map.get(m.owner || 'other') ?? []
      list.push(m)
      map.set(m.owner || 'other', list)
    }
    const cmp = sortCmp(sort)
    if (cmp) for (const list of map.values()) list.sort(cmp)
    const out = [...map.entries()]
    // With a sort on, the family holding the best-placed model comes first.
    return cmp ? out.sort((a, b) => cmp(a[1][0], b[1][0]) || a[0].localeCompare(b[0])) : out.sort((a, b) => a[0].localeCompare(b[0]))
  }, [rows, query, sort, billingF, thinkF, providerF, compatF])

  const providerOptions = React.useMemo(() => {
    const set = new Set<string>()
    for (const m of rows ?? []) {
      if (m.provider) set.add(m.provider)
    }
    return [...set].sort()
  }, [rows])

  const filtering =
    billingF !== 'all' || thinkF !== 'all' || providerF !== 'all' || compatF.length > 0 || query !== ''

  const visible = React.useMemo(() => families.flatMap(([, list]) => list), [families])
  const toggle = (id: string, on: boolean) => setMany([id], on)

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent wide>
        <DialogHeader>
          <DialogTitle>Choose the models of “{item.name}”</DialogTitle>
          <DialogDescription>
            Free and discounted models of this category are ticked for you. Untick one you do not want and it stays
            out, even after the catalog syncs.
          </DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-3">
          <div className="relative">
            <Search className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-text-muted" />
            <Input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="Search models or providers"
              className="pl-9"
            />
          </div>

          <div className="grid grid-cols-1 gap-2 sm:grid-cols-4">
            <PickSelect label="Sort" value={sort} onChange={setSort} options={SORTS} />
            <PickSelect label="Billing" value={billingF} onChange={setBillingF} options={BILLING_FILTERS} />
            <PickSelect label="Thinking" value={thinkF} onChange={setThinkF} options={THINK_FILTERS} />
            <PickSelect label="Provider" value={providerF} onChange={setProviderF} options={providerOptions.map((p) => ({ value: p, label: p }))} />
          </div>

          <div className="flex flex-wrap items-center gap-2 text-xs">
            <span className="text-text-muted font-medium">Works with:</span>
            {['claude-code', 'codex', 'open-code'].map((key) => {
              const on = compatF.includes(key)
              return (
                <button
                  key={key}
                  type="button"
                  onClick={() => {
                    if (on) setCompatF(compatF.filter((c) => c !== key))
                    else setCompatF([...compatF, key])
                  }}
                  className={cn(
                    'inline-flex items-center gap-1.5 rounded-md border px-2 py-1 text-left text-text transition-colors',
                    on ? 'bg-primary text-primary-text border-primary' : 'border-border hover:border-border-strong',
                  )}
                >
                  <input
                    type="checkbox"
                    checked={on}
                    onChange={() => {}}
                    readOnly
                    className="size-3 shrink-0 accent-primary"
                  />
                  <span>{COMPAT_LABELS[key]}</span>
                </button>
              )
            })}
          </div>

          {rows && families.length > 0 && (
            <div className="flex flex-wrap items-center gap-2">
              <Button variant="ghost" size="sm" onClick={() => setMany(visible.filter((m) => m.callable).map((m) => m.id), true)}>
                Select all
              </Button>
              <Button variant="ghost" size="sm" onClick={() => setMany(visible.map((m) => m.id), false)}>
                Unselect all
              </Button>
              <span className="text-xs text-text-muted">{filtering ? 'Applies to the models shown' : 'Applies to every model'}</span>
            </div>
          )}

          {mix && (
            <p className="text-xs text-text-muted">
              Prices marked ≈ are for one average request of this client over the last 7 days: {tok(mix.avg_in_tok ?? 0)} in
              {mix.cached_share ? ` (${Math.round(mix.cached_share * 100)}% cached)` : ''}, {tok(mix.avg_out_tok ?? 0)} out.
            </p>
          )}

          {!rows ? (
            <p className="py-8 text-center text-sm text-text-muted">Loading the catalog…</p>
          ) : families.length === 0 ? (
            <p className="py-8 text-center text-sm text-text-muted">No provider has a model of this kind.</p>
          ) : (
            <div className="space-y-2">
              {families.map(([owner, list]) => {
                const ids = list.map((m) => m.id)
                const picked = ids.filter(isOn).length
                const all = picked === ids.length
                const providers = [...new Set(list.map((m) => m.provider).filter(Boolean))].sort()
                return (
                  <div key={owner} className="rounded-md border border-border">
                    <button
                      className="flex w-full items-center gap-2 px-3 py-2 text-left text-sm font-medium transition-colors hover:bg-surface-hover"
                      onClick={() => setOpen((o) => ({ ...o, [owner]: !o[owner] }))}
                    >
                      <ChevronDown className={cn('size-4 shrink-0 text-text-muted transition-transform', open[owner] && 'rotate-180')} />
                      <span className="truncate">{owner}</span>
                      {providers.length > 0 && (
                        <span className="flex flex-wrap items-center gap-1">
                          {providers.map((p) => (
                            <Badge key={p} tone="outline" className="px-1.5 py-0 text-[11px] font-normal text-text-muted">
                              {p}
                            </Badge>
                          ))}
                        </span>
                      )}
                      <span className="tabular ml-auto shrink-0 text-xs text-text-muted">
                        {picked}/{ids.length}
                      </span>
                      <span
                        role="checkbox"
                        aria-checked={all}
                        tabIndex={0}
                        onClick={(e) => {
                          e.stopPropagation()
                          setMany(ids, !all)
                        }}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.stopPropagation()
                            e.preventDefault()
                            setMany(ids, !all)
                          }
                        }}
                        className={cn(
                          'flex size-4 items-center justify-center rounded border transition-colors',
                          all ? 'border-primary bg-primary text-white' : 'border-border-strong',
                        )}
                        aria-label={`Select all ${owner} models`}
                      >
                        {all && <Check className="size-3" />}
                      </span>
                    </button>

                    {(open[owner] || filtering) && (
                      <div className="border-t border-border">
                        {list.map((m) => {
                          const on = isOn(m.id)
                          return (
                            <label
                              key={m.id}
                              className={cn(
                                'flex cursor-pointer items-start gap-3 border-b border-border-subtle px-3 py-2 text-xs last:border-0',
                                on && 'bg-primary-soft/40',
                              )}
                            >
                              <input
                                type="checkbox"
                                className="mt-0.5 size-3.5 shrink-0 rounded border-border-strong accent-primary"
                                checked={on}
                                onChange={(e) => toggle(m.id, e.target.checked)}
                              />
                              <div className="min-w-0 flex-1 space-y-1">
                                <div className="flex items-center gap-2">
                                  <span className="mono min-w-0 truncate">{m.id}</span>
                                  {m.provider && (
                                    <Badge
                                      tone="outline"
                                      className="shrink-0 px-1.5 py-0 text-[11px] font-medium"
                                      title={`Provider: ${m.provider}`}
                                    >
                                      {m.provider}
                                    </Badge>
                                  )}
                                  <span className="tabular ml-auto shrink-0 text-text-muted">{ctx(m.context)}</span>
                                </div>
                                <div className="flex flex-wrap items-center gap-1.5">
                                  {m.callable && <BillingBadge billing={m.billing} />}
                                  {!m.callable && <Badge tone="danger">no key may call it</Badge>}
                                  <ProtocolBadge m={m} />
                                  <EffortBadge m={m} />
                                  <span className="tabular ml-auto text-text-muted">
                                    {priceLine(m)}
                                    {m.mix_cost_known && (
                                      <span className="ml-2 text-text-secondary" title="One average request of this client at today's prices">
                                        ≈ {money(m.mix_cost_usd)}/req
                                      </span>
                                    )}
                                  </span>
                                </div>
                              </div>
                            </label>
                          )
                        })}
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </DialogBody>
        <DialogFooter>
          <span className="mr-auto text-xs text-text-muted">{draft.length} models ticked</span>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" onClick={() => onSave(draft)}>
            Use these models
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** RenameNameDialog renames the model name the app asks for. */
function RenameNameDialog({
  client,
  name: currentName,
  onClose,
  onDone,
}: {
  client: string
  name: string
  onClose: () => void
  onDone: (newName: string) => void
}) {
  const [name, setName] = React.useState(currentName)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState('')

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Rename “{currentName}”</DialogTitle>
          <DialogDescription>
            The name is the model your app asks for. Renaming it means the app must ask for the new name.
          </DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-4">
          <Field label="New name" htmlFor="rename-model-name">
            <Input id="rename-model-name" value={name} onChange={(e) => setName(e.target.value)} autoFocus />
          </Field>
          {error && <p className="text-sm text-danger-text">{error}</p>}
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button
            variant="primary"
            disabled={busy || !name.trim() || name === currentName}
            onClick={async () => {
              setBusy(true)
              setError('')
              try {
                await api('names', {
                  method: 'POST',
                  body: { client, action: 'rename', name: currentName, new_name: name.trim() },
                })
                onDone(name.trim())
              } catch (e) {
                setError((e as Error).message)
                setBusy(false)
              }
            }}
          >
            Rename
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

const SORTS = [
  { value: 'default', label: 'By family' },
  { value: 'price_asc', label: 'Price, free first' },
  { value: 'price_desc', label: 'Price, dearest first' },
  { value: 'ctx_asc', label: 'Context, smallest first' },
  { value: 'ctx_desc', label: 'Context, largest first' },
]
const BILLING_FILTERS = [
  { value: 'all', label: 'Any price' },
  { value: 'free', label: 'Free' },
  { value: 'paid', label: 'Paid' },
]
const THINK_FILTERS = [
  { value: 'all', label: 'Any thinking' },
  { value: 'off', label: 'No thinking' },
  { value: 'on', label: 'Thinks (any effort)' },
  ...['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'].map((l) => ({ value: `e:${l}`, label: `Effort: ${l}` })),
]

const COMPAT_LABELS: Record<string, string> = {
  'claude-code': 'Claude Code',
  codex: 'Codex CLI',
  'open-code': 'Open Code',
}

function PickSelect({
  label,
  value,
  onChange,
  options,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  options: { value: string; label: string }[]
}) {
  return (
    <Select value={value} onValueChange={onChange}>
      <SelectTrigger aria-label={label}>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {options.map((o) => (
          <SelectItem key={o.value} value={o.value}>
            {o.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}

/** priceKey ranks a model by price: free is 0, then one average request, else the reference cost, else in + out. */
const priceKey = (m: CatalogRow) =>
  m.free ? 0 : m.mix_cost_known ? m.mix_cost_usd : m.ref_cost_known ? m.ref_cost_usd : m.in_usd + m.out_usd

function sortCmp(sort: string): ((a: CatalogRow, b: CatalogRow) => number) | null {
  switch (sort) {
    case 'price_asc':
      return (a, b) => priceKey(a) - priceKey(b) || a.id.localeCompare(b.id)
    case 'price_desc':
      return (a, b) => priceKey(b) - priceKey(a) || a.id.localeCompare(b.id)
    case 'ctx_asc':
      return (a, b) => a.context - b.context || a.id.localeCompare(b.id)
    case 'ctx_desc':
      return (a, b) => b.context - a.context || a.id.localeCompare(b.id)
  }
  return null
}

function matchBilling(m: CatalogRow, f: string): boolean {
  if (f === 'all') return true
  return f === 'free' ? m.free : !m.free
}

function matchThinking(m: CatalogRow, f: string): boolean {
  if (f === 'all') return true
  const levels = m.effort_levels ?? []
  const thinks = m.reasoning || levels.length > 0 || !!m.effort_toggle
  if (f === 'off') return !thinks
  if (f === 'on') return thinks
  const l = f.slice(2)
  return levels.includes(l) || (l === 'none' && !!m.effort_toggle)
}

/** matchProvider keeps models whose provider equals the selected filter ('all' = everything). */
function matchProvider(m: CatalogRow, f: string): boolean {
  if (f === 'all') return true
  return m.provider === f
}

/** matchCompat keeps models compatible with any of the selected harnesses (OR across selections). */
function matchCompat(m: CatalogRow, f: string[]): boolean {
  if (f.length === 0) return true
  const supportsAnthropic = m.protocols?.some((p) => anthropicProtos.has(p)) ?? false
  const supportsOpenAI = m.endpoint === 'chat'
  const byKey: Record<string, boolean> = {
    'claude-code': supportsAnthropic,
    codex: supportsOpenAI,
    'open-code': supportsOpenAI,
  }
  return f.some((k) => byKey[k])
}

/** tok is a token count read at a glance: 540, 3.2k. */
const tok = (n: number) => (n >= 1000 ? `${(n / 1000).toFixed(1).replace(/\.0$/, '')}k` : `${Math.round(n)}`)

const effortShort: Record<string, string> = { none: 'none', minimal: 'min', low: 'low', medium: 'med', high: 'high', xhigh: 'xhigh', max: 'max' }

const anthropicProtos = new Set(['anthropic_messages', 'anthropic', 'messages'])

/**
 * ProtocolBadge flags chat models that do not accept Anthropic /v1/messages (Claude Code).
 * Models that support it (or publish no protocol list) stay quiet.
 */
function ProtocolBadge({ m }: { m: CatalogRow }) {
  if (m.endpoint !== 'chat' || !m.protocols || m.protocols.length === 0) return null
  if (m.protocols.some((p) => anthropicProtos.has(p))) return null
  return (
    <Badge
      tone="warning"
      title={`Does not accept /v1/messages (Claude Code). Supports: ${m.protocols.join(', ')}.`}
    >
      no /v1/messages
    </Badge>
  )
}

/**
 * EffortBadge says whether a model reasons and which efforts it takes. The catalog's levels are a hint, not a
 * promise (ADR 0026): an effort the gateway has seen the model refuse is struck out, and the tooltip has the
 * full wording. A model that publishes nothing and does not reason shows nothing, to keep the row quiet.
 */
function EffortBadge({ m }: { m: CatalogRow }) {
  const levels = m.effort_levels ?? []
  const refused = m.effort_refused ?? []
  if (!m.reasoning && levels.length === 0 && !m.effort_toggle) return null
  const title = [
    levels.length ? `Efforts the catalog lists: ${levels.join(', ')}.` : 'The catalog lists no effort levels.',
    m.effort_toggle ? 'Reasoning can be switched off.' : '',
    refused.length ? `Seen answering HTTP 400 to: ${refused.join(', ')} (xellter sends it without).` : '',
  ]
    .filter(Boolean)
    .join(' ')
  return (
    <Badge tone="accent" title={title}>
      <Brain className="size-3" aria-hidden />
      {levels.length === 0 ? (
        'thinks'
      ) : (
        <span>
          {levels.map((l, i) => (
            <span key={l} className={cn(refused.includes(l) && 'line-through opacity-60')}>
              {i > 0 && ' · '}
              {effortShort[l] ?? l}
            </span>
          ))}
        </span>
      )}
    </Badge>
  )
}

function priceLine(m: CatalogRow): string {
  const unit = (m.lines ?? []).map((l) => `${money(l.usd)}/${l.unit}`).join(' · ')
  if (!m.free && !m.in_usd && !m.out_usd && unit) return unit
  const p = (v: number) => (v > 0 ? money(v) : m.free ? money(0) : '—')
  return `in ${p(m.in_usd)} · out ${p(m.out_usd)}`
}

/** groupReasons groups the left-out models by the reason they were left out. */
function groupReasons(rejected: { model: string; why: string }[]): [string, string[]][] {
  const map = new Map<string, string[]>()
  for (const r of rejected) {
    const list = map.get(r.why) ?? []
    list.push(r.model)
    map.set(r.why, list)
  }
  return [...map.entries()].sort((a, b) => b[1].length - a[1].length)
}
