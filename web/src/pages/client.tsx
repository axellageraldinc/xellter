import * as React from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { Activity, Copy, KeyRound, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { api } from '@/lib/api'
import type { ClientDetail, CategoryOption } from '@/lib/types'
import { ago, pl, setDisplayCurrency } from '@/lib/format'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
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
import { Empty } from '@/components/ui/table'
import { Page } from '@/components/shell'
import { useToast } from '@/components/ui/toast'
import { NameCard } from '@/pages/preset'

/** ClientDetailPage is one client: its settings and its model names. */
export function ClientDetailPage() {
  const { name = '' } = useParams()
  const [d, setD] = React.useState<ClientDetail | null>(null)
  const [adding, setAdding] = React.useState<CategoryOption | null>(null)
  const [newKey, setNewKey] = React.useState<{ client: string; key: string } | null>(null)
  const nav = useNavigate()
  const toast = useToast()

  const load = React.useCallback(async () => {
    const res = await api<ClientDetail>(`client?name=${encodeURIComponent(name)}`)
    setDisplayCurrency(res.display_currency, res.usd_idr)
    setD(res)
  }, [name])

  React.useEffect(() => {
    load().catch((e) => toast.push(e.message, 'bad'))
  }, [load, toast])

  if (!d) return <Page title={name}>Loading…</Page>

  const takenNames = new Set(d.names.map((p) => p.name))
  const missing = d.categories.filter((c) => !c.fixed || !takenNames.has(c.name))
  const keyOf = (c: CategoryOption) => `${c.category}:${c.name}`

  return (
    <Page
      title={
        <span className="flex items-center gap-2">
          {d.client.name}
          {!d.client.enabled && <Badge tone="danger">disabled</Badge>}
        </span>
      }
      subtitle={`${pl(d.names.length, 'model name')} · xellter key ${d.client.key_hint || 'none'}`}
      actions={
        <>
          <Button variant="outline" size="sm" onClick={() => nav(`/usage?client=${encodeURIComponent(d.client.name)}`)}>
            <Activity />
            Usage
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={async () => {
              if (!confirm(`Create a new key for ${d.client.name}? The old key stops working at once.`)) return
              try {
                const r = await api<{ key: string }>('clients', {
                  method: 'POST',
                  body: { action: 'rotate', name: d.client.name },
                })
                setNewKey({ client: d.client.name, key: r.key })
              } catch (e) {
                toast.push((e as Error).message, 'bad')
              }
            }}
          >
            <KeyRound />
            New xellter key
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={async () => {
              try {
                await api(`recompute?client=${encodeURIComponent(d.client.name)}`, { method: 'POST' })
                toast.push('Rankings recalculated')
                await load()
              } catch (e) {
                toast.push((e as Error).message, 'bad')
              }
            }}
          >
            <RefreshCw />
            Recalculate
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={async () => {
              if (!confirm(`Delete client “${d.client.name}”? Its model names and xellter key are removed. Usage history stays.`)) return
              try {
                await api('clients', { method: 'POST', body: { action: 'delete', name: d.client.name } })
                toast.push('Client deleted')
                nav('/clients')
              } catch (e) {
                toast.push((e as Error).message, 'bad')
              }
            }}
          >
            <Trash2 />
            Delete
          </Button>
        </>
      }
    >
      <Card>
        <CardContent className="grid gap-5 py-4 sm:grid-cols-2 lg:grid-cols-3">
          <Field label="Purpose" hint="How this client's text model names are scored.">
            <Select
              value={d.client.purpose}
              onValueChange={async (purpose) => {
                try {
                  await api('clients', {
                    method: 'POST',
                    body: { action: 'update', name: d.client.name, purpose, enabled: d.client.enabled, note: d.client.note },
                  })
                  toast.push('Purpose saved')
                  await load()
                } catch (e) {
                  toast.push((e as Error).message, 'bad')
                }
              }}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {d.purposes.map((p) => (
                  <SelectItem key={p.value} value={p.value}>
                    {p.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>

          <div className="flex items-center justify-between gap-4 sm:border-l sm:border-border sm:pl-5">
            <div>
              <div className="text-xs font-medium text-text-secondary">Serving</div>
              <div className="mt-0.5 text-xs text-text-muted">
                {d.client.enabled ? 'This client is served' : 'This client is refused'}
              </div>
            </div>
            <Switch
              checked={d.client.enabled}
              onCheckedChange={async (enabled) => {
                try {
                  await api('clients', {
                    method: 'POST',
                    body: { action: 'update', name: d.client.name, purpose: d.client.purpose, enabled, note: d.client.note },
                  })
                  toast.push(enabled ? 'Client enabled' : 'Client disabled')
                  await load()
                } catch (e) {
                  toast.push((e as Error).message, 'bad')
                }
              }}
            />
          </div>

          <div className="sm:col-span-2 lg:col-span-1 lg:border-l lg:border-border lg:pl-5">
            <div className="text-xs font-medium text-text-secondary">Rankings</div>
            <div className="mt-1 text-xs text-text-muted">
              {d.computed_at && !d.computed_at.startsWith('0001')
                ? 'Computed ' + ago(d.computed_at)
                : 'Not computed yet'}
            </div>
            <div className="mt-0.5 text-xs text-text-muted">
              Refreshed every {d.routing.rank_refresh_minutes || '—'} min, after catalog sync, or on Recalculate.
            </div>
          </div>
        </CardContent>
      </Card>

      <div className="mt-8 mb-3 flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-sm font-semibold tracking-tight text-text">Model names</h2>
        {missing.length > 0 && (
          <Select onValueChange={(k) => setAdding(d.categories.find((c) => keyOf(c) === k) ?? null)}>
            <SelectTrigger className="w-auto" aria-label="Add a model name">
              <span className="flex items-center gap-1.5">
                <Plus className="size-4" />
                Add name
              </span>
            </SelectTrigger>
            <SelectContent>
              {missing.map((c) => (
                <SelectItem key={keyOf(c)} value={keyOf(c)}>
                  {c.fixed ? `${c.label} (${c.name})` : c.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
      </div>
      <p className="mb-4 text-sm text-text-muted">
        Each name is the model your app asks for. Pick the models in its pool from any configured provider and
        choose a preset (Cheapest, Balanced, Best Quality, Fastest) to order them.
      </p>

      {d.names.length === 0 ? (
        <Card>
          <Empty>No model names yet. Add one for each category this client uses.</Empty>
        </Card>
      ) : (
        <div className="grid gap-4 xl:grid-cols-2">
          {d.names.map((p) => (
            <NameCard key={p.name} client={d.client.name} item={p} onChanged={load} />
          ))}
        </div>
      )}

      {adding && (
        <AddNameDialog
          client={d.client.name}
          option={adding}
          taken={d.names.map((p) => p.name)}
          onClose={() => setAdding(null)}
          onDone={async () => {
            setAdding(null)
            toast.push('Model name added')
            await load()
          }}
        />
      )}
      {newKey && (
        <KeyDialog
          client={newKey.client}
          apiKey={newKey.key}
          onClose={() => {
            setNewKey(null)
            load().catch(() => {})
          }}
        />
      )}
    </Page>
  )
}

/** AddNameDialog creates a virtual model name for the client. */
function AddNameDialog({
  client,
  option,
  taken,
  onClose,
  onDone,
}: {
  client: string
  option: CategoryOption
  taken: string[]
  onClose: () => void
  onDone: () => void
}) {
  const [name, setName] = React.useState(option.fixed ? option.name : '')
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState('')

  async function create() {
    if (taken.includes(name.trim())) {
      setError('This client already has a model with that name.')
      return
    }
    setBusy(true)
    setError('')
    try {
      await api('names', {
        method: 'POST',
        body: option.fixed
          ? { client, action: 'save', name: name.trim(), category: option.category, preset: 'cheapest', sticky: false, models: [] }
          : { client, action: 'save', name: name.trim(), category: option.category, preset: 'balanced', models: [] },
      })
      onDone()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{option.fixed ? `New model name: ${option.label}` : 'New model name'}</DialogTitle>
          <DialogDescription>
            {option.fixed
              ? 'A pool of fast models for spoken conversations. The app asks for it by this exact name. Pick the models and preset afterwards.'
              : 'The name is what your app sends in the "model" field. A client can hold as many model names per category as it likes.'}
          </DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-4">
          <Field label="Model name" htmlFor="model-name" hint={option.fixed ? 'Fixed.' : 'Letters, digits, dot, dash and underscore.'}>
            <Input
              id="model-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="e.g. my-fast-text"
              disabled={option.fixed}
              autoFocus
            />
          </Field>
          <Field label="Category">
            <Input value={option.category} disabled />
          </Field>
          {error && <p className="text-sm text-danger-text">{error}</p>}
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" disabled={busy || !name.trim()} onClick={create}>
            {busy ? 'Adding…' : 'Add name'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** KeyDialog shows an xellter key once, with a copy button. */
export function KeyDialog({ client, apiKey, onClose }: { client: string; apiKey: string; onClose: () => void }) {
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>xellter key for {client}</DialogTitle>
          <DialogDescription>
            Copy it now; it is not stored and cannot be shown again. The app uses it as its API key with the base
            URL <span className="mono">{location.origin}/v1</span>.
          </DialogDescription>
        </DialogHeader>
        <DialogBody>
          <div className="select-all break-all rounded-md border border-dashed border-primary bg-primary-soft px-3 py-2.5 font-mono text-sm">
            {apiKey}
          </div>
        </DialogBody>
        <DialogFooter>
          <Button
            variant="outline"
            onClick={() =>
              navigator.clipboard
                ?.writeText(apiKey)
                .then(() => {})
                .catch(() => {})
            }
          >
            <Copy />
            Copy
          </Button>
          <Button variant="primary" onClick={onClose}>
            Done
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
