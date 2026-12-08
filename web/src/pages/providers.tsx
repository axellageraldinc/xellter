import * as React from 'react'
import { KeyRound, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { api } from '@/lib/api'
import type { ProviderOption, ProvidersResponse, ProviderUsageRow } from '@/lib/types'
import { money, num, pl, setDisplayCurrency } from '@/lib/format'
import { Badge, Dot } from '@/components/ui/badge'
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
import { Empty } from '@/components/ui/table'
import { Page } from '@/components/shell'
import { useToast } from '@/components/ui/toast'

type ProviderMeta = {
  label: string
  badge: string
  summary: string
  defaultUrl: string
  placeholder: string
}

const PROVIDER_META: Record<string, ProviderMeta> = {
  openai: {
    label: 'OpenAI-compatible',
    badge: 'OpenAI-compat',
    summary:
      'Bearer auth with /v1/models, /v1/chat/completions, /v1/responses, /v1/systemone, and media endpoints. Works with most OpenAI-compatible APIs.',
    defaultUrl: 'https://api.openai.com',
    placeholder: 'https://api.example.com',
  },
  openrouter: {
    label: 'OpenRouter',
    badge: 'OpenRouter',
    summary:
      'Bearer auth with OpenRouter’s /v1/models catalog (live USD pricing), multi-protocol routing, and optional account balance polling.',
    defaultUrl: 'https://openrouter.ai/api',
    placeholder: 'https://openrouter.ai/api',
  },
  anthropic: {
    label: 'Anthropic (native)',
    badge: 'Anthropic',
    summary: 'x-api-key header with Anthropic’s native /v1/messages API and model catalog.',
    defaultUrl: 'https://api.anthropic.com',
    placeholder: 'https://api.anthropic.com',
  },
  gemini: {
    label: 'Google Gemini (native)',
    badge: 'Gemini',
    summary: 'x-goog-api-key header with Google’s native /v1beta/models/*:generateContent API.',
    defaultUrl: 'https://generativelanguage.googleapis.com',
    placeholder: 'https://generativelanguage.googleapis.com',
  },
  typesafe: {
    label: 'System One (TypeSafe)',
    badge: 'System One',
    summary: 'Bearer auth dedicated to the /v1/systemone structured decision API.',
    defaultUrl: 'https://api.typesafe.ai',
    placeholder: 'https://api.typesafe.ai',
  },
  kenari: {
    label: 'Kenari',
    badge: 'Kenari',
    summary: 'Kenari catalog, currency conversion, promo/plan quota polling, key probing, and /v1/x/search.',
    defaultUrl: 'https://kenari.id',
    placeholder: 'https://kenari.id',
  },
}

const metaOf = (t: string): ProviderMeta =>
  PROVIDER_META[t] ?? {
    label: t,
    badge: t,
    summary: 'Custom provider adapter.',
    defaultUrl: '',
    placeholder: 'https://api.example.com',
  }

type Dlg =
  | { kind: 'add' }
  | { kind: 'edit'; p: ProviderOption }
  | { kind: 'account'; p: ProviderOption }
  | { kind: 'add-key'; provider: string }

function fmtTokens(u?: ProviderUsageRow) {
  const total = (u?.in_tok ?? 0) + (u?.out_tok ?? 0)
  if (total >= 1_000_000) return `${(total / 1_000_000).toFixed(1)}M tok`
  if (total >= 1_000) return `${Math.round(total / 1_000)}k tok`
  return `${num(total)} tok`
}

/** ProvidersPage manages upstream providers, their shared API keys, and per-provider usage. */
export function ProvidersPage() {
  const [data, setData] = React.useState<ProvidersResponse | null>(null)
  const [dlg, setDlg] = React.useState<Dlg | null>(null)
  const [refreshing, setRefreshing] = React.useState(false)
  const toast = useToast()

  const load = React.useCallback(async () => {
    const res = await api<ProvidersResponse>('providers')
    setDisplayCurrency(res.display_currency, res.usd_idr)
    setData(res)
  }, [])

  React.useEffect(() => {
    load().catch((e) => toast.push(e.message, 'bad'))
  }, [load, toast])

  const call = async (path: string, body: Record<string, unknown>, ok: string) => {
    try {
      await api(path, { method: 'POST', body })
      toast.push(ok)
      setDlg(null)
      await load()
    } catch (e) {
      toast.push((e as Error).message, 'bad')
    }
  }

  if (!data) return <Page title="Providers">Loading…</Page>

  const types = data.types ?? ['openai', 'openrouter', 'anthropic', 'gemini', 'typesafe', 'kenari']
  const providers = data.providers ?? []

  return (
    <Page
      title="Providers"
      subtitle="Upstream LLM providers and their API keys. All keys added here are shared across clients."
      actions={
        <>
          <Button
            variant="outline"
            size="sm"
            disabled={refreshing}
            onClick={async () => {
              setRefreshing(true)
              try {
                await api('catalog/refresh', { method: 'POST' })
                toast.push('Catalog refreshed')
                await load()
              } catch (e) {
                toast.push((e as Error).message, 'bad')
              } finally {
                setRefreshing(false)
              }
            }}
          >
            <RefreshCw className={refreshing ? 'animate-spin' : ''} />
            Refresh catalog
          </Button>
          <Button variant="primary" size="sm" onClick={() => setDlg({ kind: 'add' })}>
            <Plus />
            Add provider
          </Button>
        </>
      }
    >
      {providers.length === 0 ? (
        <Card>
          <Empty>No providers configured yet. Add a provider and an API key to load its models.</Empty>
        </Card>
      ) : (
        <div className="space-y-4">
          {providers.map((p) => {
            const krows = p.key_rows ?? []
            const u24 = p.usage_24h
            const u30 = p.usage_30d
            const errPct24 = u24 && u24.requests > 0 ? ((u24.errors / u24.requests) * 100).toFixed(1) : '0.0'
            return (
              <Card key={p.id}>
                <CardHeader className="flex-wrap gap-3">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <CardTitle>{p.id}</CardTitle>
                      <Badge tone="neutral">{metaOf(p.type).badge}</Badge>
                      {p.account_key_configured && <Badge tone="success">account key</Badge>}
                      {p.account?.plan && <Badge tone="primary">{p.account.plan}</Badge>}
                    </div>
                    <div className="mono mt-1 truncate text-xs text-text-muted">{p.base_url}</div>
                    <div className="mt-1 text-xs text-text-muted">
                      {pl(p.models, 'model')} · {pl(p.keys, 'key')}
                      {p.account?.balance_usd !== undefined && p.account.balance_usd > 0 && (
                        <> · balance {money(p.account.balance_usd)}</>
                      )}
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Button variant="outline" size="sm" onClick={() => setDlg({ kind: 'add-key', provider: p.id })}>
                      <Plus className="size-3.5" />
                      Add key
                    </Button>
                    <Button variant="ghost" size="icon-sm" title="Edit provider" onClick={() => setDlg({ kind: 'edit', p })}>
                      <Pencil />
                    </Button>
                    {p.supports_account_key && (
                      <Button variant="ghost" size="icon-sm" title="Account key (reads plan/balance)" onClick={() => setDlg({ kind: 'account', p })}>
                        <KeyRound />
                      </Button>
                    )}
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      title="Remove provider"
                      onClick={() => {
                        if (confirm(`Remove provider “${p.id}”? Its keys and ticked models must be removed first.`))
                          void call('providers', { action: 'remove', id: p.id }, 'Provider removed')
                      }}
                    >
                      <Trash2 />
                    </Button>
                  </div>
                </CardHeader>

                <CardContent className="space-y-4">
                  <div className="grid grid-cols-2 gap-3 rounded-lg border border-border bg-surface-muted/40 p-3 sm:grid-cols-4">
                    <div>
                      <div className="text-xs text-text-muted">Requests (24 h)</div>
                      <div className="tabular mt-0.5 text-sm font-semibold">{num(u24?.requests ?? 0)}</div>
                      <div className="tabular text-xs text-text-muted">{errPct24}% failed</div>
                    </div>
                    <div>
                      <div className="text-xs text-text-muted">Spend (24 h)</div>
                      <div className="tabular mt-0.5 text-sm font-semibold">{money(u24?.cost_usd ?? 0)}</div>
                      <div className="tabular text-xs text-text-muted">{fmtTokens(u24)}</div>
                    </div>
                    <div>
                      <div className="text-xs text-text-muted">Requests (30 d)</div>
                      <div className="tabular mt-0.5 text-sm font-semibold">{num(u30?.requests ?? 0)}</div>
                      <div className="tabular text-xs text-text-muted">{num(u30?.errors ?? 0)} failed</div>
                    </div>
                    <div>
                      <div className="text-xs text-text-muted">Spend (30 d)</div>
                      <div className="tabular mt-0.5 text-sm font-semibold">{money(u30?.cost_usd ?? 0)}</div>
                      <div className="tabular text-xs text-text-muted">{fmtTokens(u30)}</div>
                    </div>
                  </div>

                  <div>
                    <div className="mb-2 text-xs font-medium text-text-secondary">API keys</div>
                    {krows.length === 0 ? (
                      <p className="text-xs text-text-muted">No API keys yet. Add one so clients can route to this provider’s models.</p>
                    ) : (
                      <div className="flex flex-wrap gap-2">
                        {krows.map((k) => {
                          const dot = k.state === 'ready' ? 'success' : k.state === 'paused' ? 'warning' : k.state === 'no secret' ? 'danger' : 'neutral'
                          return (
                            <span
                              key={k.name}
                              className="inline-flex items-center gap-1.5 rounded-md border border-border bg-surface px-2.5 py-1 text-xs"
                              title={k.last_error || k.state}
                            >
                              <Dot tone={dot} />
                              <span className="font-medium">{k.name}</span>
                              {k.hint && <span className="mono text-text-muted">{k.hint}</span>}
                              {k.capability && <Badge tone="neutral">{k.capability}</Badge>}
                              <button
                                type="button"
                                className="ml-1 text-text-muted transition-colors hover:text-danger-text"
                                title="Remove key"
                                onClick={() => {
                                  if (confirm(`Remove key “${k.name}” from ${p.id}?`))
                                    void call('keys', { provider: p.id, action: 'remove', name: k.name }, 'Key removed')
                                }}
                              >
                                ×
                              </button>
                            </span>
                          )
                        })}
                      </div>
                    )}
                  </div>
                </CardContent>
              </Card>
            )
          })}
        </div>
      )}

      {dlg?.kind === 'add' && (
        <ProviderDialog
          title="Add a provider"
          description="Pick the API format your upstream speaks and its base URL. If unsure, start with OpenAI-compatible."
          id=""
          type="openai"
          types={types}
          url={metaOf('openai').defaultUrl}
          onClose={() => setDlg(null)}
          onSave={(id, type, url) => call('providers', { action: 'add', id, type, base_url: url }, 'Provider added')}
        />
      )}
      {dlg?.kind === 'edit' && (
        <ProviderDialog
          title={`Edit ${dlg.p.id}`}
          description="API format and root URL of the provider's API."
          id={dlg.p.id}
          type={dlg.p.type}
          types={types}
          url={dlg.p.base_url}
          onClose={() => setDlg(null)}
          onSave={(id, type, url) => call('providers', { action: 'update', id, type, base_url: url }, 'Provider updated')}
        />
      )}
      {dlg?.kind === 'add-key' && (
        <ProviderKeyDialog
          provider={dlg.provider}
          onClose={() => setDlg(null)}
          onSave={(name, key) => call('keys', { provider: dlg.provider, action: 'add', name, key }, 'Key added')}
        />
      )}
      {dlg?.kind === 'account' && (
        <AccountKeyDialog
          provider={dlg.p.id}
          configured={!!dlg.p.account_key_configured}
          onClose={() => setDlg(null)}
          onSave={(key) => call('account-key', { provider: dlg.p.id, key }, key ? 'Account key saved' : 'Account key removed')}
        />
      )}
    </Page>
  )
}

function ProviderDialog({
  title,
  description,
  id: id0,
  type: type0,
  types,
  url: url0,
  onClose,
  onSave,
}: {
  title: string
  description: string
  id: string
  type: string
  types: string[]
  url: string
  onClose: () => void
  onSave: (id: string, type: string, url: string) => Promise<void>
}) {
  const [id, setId] = React.useState(id0)
  const [type, setType] = React.useState(type0)
  const [url, setUrl] = React.useState(url0)
  const [busy, setBusy] = React.useState(false)
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-4">
          {!id0 && (
            <Field label="Name" hint="Short lowercase ID (e.g. my-provider). Prefixes its models as <name>/<model>." htmlFor="prov-id">
              <Input id="prov-id" value={id} placeholder="my-provider" onChange={(e) => setId(e.target.value.toLowerCase())} autoFocus />
            </Field>
          )}
          <Field label="API format" hint={metaOf(type).summary} htmlFor="prov-type">
            <Select
              value={type}
              onValueChange={(next) => {
                const prevDefault = metaOf(type).defaultUrl
                setType(next)
                if (!id0 || url === prevDefault) {
                  setUrl(metaOf(next).defaultUrl)
                }
              }}
            >
              <SelectTrigger id="prov-type" aria-label="API format">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {types.map((t) => (
                  <SelectItem key={t} value={t}>
                    {metaOf(t).label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
          <Field label="Base URL" hint="Root URL from the provider's docs. A trailing /v1 is handled automatically." htmlFor="prov-url">
            <Input id="prov-url" value={url} placeholder={metaOf(type).placeholder} onChange={(e) => setUrl(e.target.value)} />
          </Field>
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button
            variant="primary"
            disabled={busy || !id.trim() || !url.trim()}
            onClick={async () => {
              setBusy(true)
              await onSave(id.trim(), type, url.trim())
              setBusy(false)
            }}
          >
            Save
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function ProviderKeyDialog({
  provider,
  onClose,
  onSave,
}: {
  provider: string
  onClose: () => void
  onSave: (name: string, key: string) => Promise<void>
}) {
  const [name, setName] = React.useState('main')
  const [key, setKey] = React.useState('')
  const [busy, setBusy] = React.useState(false)
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Add API key to {provider}</DialogTitle>
          <DialogDescription>
            Shared across all clients. Stored in the server&apos;s secrets file only.
          </DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-4">
          <Field label="Key name" htmlFor="pkey-name">
            <Input id="pkey-name" value={name} onChange={(e) => setName(e.target.value)} autoFocus />
          </Field>
          <Field label="API key" htmlFor="pkey-val">
            <Input id="pkey-val" type="password" autoComplete="off" placeholder="sk-…" value={key} onChange={(e) => setKey(e.target.value)} />
          </Field>
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button
            variant="primary"
            disabled={busy || !name.trim() || !key.trim()}
            onClick={async () => {
              setBusy(true)
              await onSave(name.trim(), key.trim())
              setBusy(false)
            }}
          >
            Save
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function AccountKeyDialog({
  provider,
  configured,
  onClose,
  onSave,
}: {
  provider: string
  configured: boolean
  onClose: () => void
  onSave: (key: string) => Promise<void>
}) {
  const [key, setKey] = React.useState('')
  const [busy, setBusy] = React.useState(false)
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Account key of {provider}</DialogTitle>
          <DialogDescription>
            Optional read-only key used to read plan quota and balance, never to serve requests. Stored on this server only.
          </DialogDescription>
        </DialogHeader>
        <DialogBody>
          <Field label="Account key" htmlFor="acct-key">
            <Input id="acct-key" type="password" autoComplete="off" value={key} onChange={(e) => setKey(e.target.value)} />
          </Field>
        </DialogBody>
        <DialogFooter>
          {configured && (
            <Button
              variant="ghost"
              className="mr-auto text-danger-text"
              disabled={busy}
              onClick={async () => {
                setBusy(true)
                await onSave('')
                setBusy(false)
              }}
            >
              Remove key
            </Button>
          )}
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button
            variant="primary"
            disabled={busy || !key.trim()}
            onClick={async () => {
              setBusy(true)
              await onSave(key.trim())
              setBusy(false)
            }}
          >
            Save
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
