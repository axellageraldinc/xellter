import * as React from 'react'
import { KeyRound, Pencil, Plus, Trash2 } from 'lucide-react'
import { api } from '@/lib/api'
import type { Overview } from '@/lib/types'
import { pl } from '@/lib/format'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardHeader, CardTitle } from '@/components/ui/card'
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
import { Table, TBody, TD, TH, THead, TR } from '@/components/ui/table'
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
      'Bearer auth with /v1/models, /v1/chat/completions, /v1/responses, /v1/systemone, and media endpoints. Use this for OpenAI, SubQ.AI, DeepSeek, Groq, Together, Fireworks, Ollama, vLLM, and most third-party gateways.',
    defaultUrl: 'https://api.openai.com',
    placeholder: 'https://api.subq.ai',
  },
  openrouter: {
    label: 'OpenRouter',
    badge: 'OpenRouter',
    summary:
      'Bearer auth with OpenRouter’s /v1/models catalog (live USD pricing), chat/Anthropic/embeddings routing, and optional account balance polling.',
    defaultUrl: 'https://openrouter.ai/api',
    placeholder: 'https://openrouter.ai/api',
  },
  anthropic: {
    label: 'Anthropic (native)',
    badge: 'Anthropic',
    summary: 'x-api-key header with Anthropic’s native /v1/messages API and Claude model catalog.',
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
    label: 'TypeSafe (System One)',
    badge: 'TypeSafe',
    summary: 'Bearer auth dedicated to TypeSafe AI’s /v1/systemone decision API (Jev models).',
    defaultUrl: 'https://api.typesafe.ai',
    placeholder: 'https://api.typesafe.ai',
  },
  kenari: {
    label: 'Kenari',
    badge: 'Kenari',
    summary: 'kenari.id catalog, IDR→USD pricing conversion, promo/plan quota polling, key probing, and /v1/x/search.',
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
  | { kind: 'url'; id: string; type: string; url: string }
  | { kind: 'account'; id: string }
  | { kind: 'add-key'; provider: string }

/**
 * ProvidersCard manages all configured upstream providers and their API keys.
 * Keys live under providers (shared across clients by default, or optionally
 * scoped to specific clients).
 */
export function ProvidersCard({ data, reload }: { data: Overview; reload: () => Promise<void> }) {
  const toast = useToast()
  const [dlg, setDlg] = React.useState<Dlg | null>(null)
  const types = data.provider_types ?? ['openai', 'openrouter', 'anthropic', 'gemini', 'typesafe', 'kenari']

  const call = async (path: string, body: Record<string, unknown>, ok: string) => {
    try {
      await api(path, { method: 'POST', body })
      toast.push(ok)
      setDlg(null)
      await reload()
    } catch (e) {
      toast.push((e as Error).message, 'bad')
    }
  }

  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle>Providers</CardTitle>
        <Button variant="outline" size="sm" onClick={() => setDlg({ kind: 'add' })}>
          <Plus />
          Add provider
        </Button>
      </CardHeader>
      <Table>
        <THead>
          <TR>
            <TH>Provider</TH>
            <TH />
          </TR>
        </THead>
        <TBody>
          {data.providers.map((p) => {
            const ak = data.account_keys.find((k) => k.provider === p.id)
            const krows = p.key_rows ?? []
            return (
              <TR key={p.id}>
                <TD>
                  <div className="flex flex-wrap items-center gap-2 font-medium">
                    {p.id}
                    <Badge tone="neutral">{metaOf(p.type).badge}</Badge>
                    {ak?.configured && <Badge tone="success">account key</Badge>}
                  </div>
                  <div className="mono mt-0.5 max-w-[14rem] truncate text-xs text-text-muted sm:max-w-none">{p.base_url}</div>
                  <div className="mt-0.5 text-xs text-text-muted">
                    {pl(p.models, 'model')} · {pl(p.keys, 'key')}
                  </div>
                  {krows.length > 0 && (
                    <div className="mt-2 flex flex-wrap gap-1.5">
                      {krows.map((k) => (
                        <span
                          key={k.name}
                          className="inline-flex items-center gap-1.5 rounded-md border border-border-subtle bg-bg-subtle px-2 py-0.5 text-xs"
                        >
                          <span className="font-medium">{k.name}</span>
                          {k.hint && <span className="mono text-text-muted">{k.hint}</span>}
                          {k.clients && k.clients.length > 0 ? (
                            <span className="text-text-muted">({k.clients.join(', ')})</span>
                          ) : (
                            <span className="text-text-muted">(shared)</span>
                          )}
                          {k.capability && <Badge tone="neutral">{k.capability}</Badge>}
                          <button
                            type="button"
                            className="ml-0.5 text-text-muted hover:text-danger-text"
                            title="Remove key"
                            onClick={() => {
                              if (confirm(`Remove key “${k.name}” from ${p.id}?`))
                                void call('keys', { provider: p.id, action: 'remove', name: k.name }, 'Key removed')
                            }}
                          >
                            ×
                          </button>
                        </span>
                      ))}
                    </div>
                  )}
                </TD>
                <TD className="text-right align-top">
                  <div className="flex justify-end gap-1">
                    <Button variant="ghost" size="sm" title="Add API key" onClick={() => setDlg({ kind: 'add-key', provider: p.id })}>
                      <Plus className="h-3.5 w-3.5" />
                      Key
                    </Button>
                    <Button variant="ghost" size="icon-sm" title="Edit provider" onClick={() => setDlg({ kind: 'url', id: p.id, type: p.type, url: p.base_url })}>
                      <Pencil />
                    </Button>
                    {(p.type === 'kenari' || p.type === 'openrouter') && (
                      <Button variant="ghost" size="icon-sm" title="Account key (reads plan/balance)" onClick={() => setDlg({ kind: 'account', id: p.id })}>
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
                </TD>
              </TR>
            )
          })}
        </TBody>
      </Table>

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
      {dlg?.kind === 'url' && (
        <ProviderDialog
          title={`Edit ${dlg.id}`}
          description="API format and root URL of the provider's API."
          id={dlg.id}
          type={dlg.type}
          types={types}
          url={dlg.url}
          onClose={() => setDlg(null)}
          onSave={(id, type, url) => call('providers', { action: 'update', id, type, base_url: url }, 'Provider updated')}
        />
      )}
      {dlg?.kind === 'add-key' && (
        <ProviderKeyDialog
          provider={dlg.provider}
          clients={data.clients.map((c) => c.name)}
          onClose={() => setDlg(null)}
          onSave={(name, key, clients) =>
            call('keys', { provider: dlg.provider, action: 'add', name, key, clients }, 'Key added')
          }
        />
      )}
      {dlg?.kind === 'account' && (
        <AccountKeyDialog
          provider={dlg.id}
          configured={!!data.account_keys.find((k) => k.provider === dlg.id)?.configured}
          onClose={() => setDlg(null)}
          onSave={(key) => call('account-key', { provider: dlg.id, key }, key ? 'Account key saved' : 'Account key removed')}
        />
      )}
    </Card>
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
            <Field label="Name" hint="Short lowercase ID (e.g. subq, openrouter). Prefixes its models as <name>/<model>." htmlFor="prov-id">
              <Input id="prov-id" value={id} placeholder="subq" onChange={(e) => setId(e.target.value.toLowerCase())} autoFocus />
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
  clients,
  onClose,
  onSave,
}: {
  provider: string
  clients: string[]
  onClose: () => void
  onSave: (name: string, key: string, clients: string[]) => Promise<void>
}) {
  const [name, setName] = React.useState('main')
  const [key, setKey] = React.useState('')
  const [scope, setScope] = React.useState<string>('__all__')
  const [busy, setBusy] = React.useState(false)
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Add API key to {provider}</DialogTitle>
          <DialogDescription>
            Keys are shared across all clients by default, or you can restrict a key to a single client. Stored in the server&apos;s secrets file only.
          </DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-4">
          <Field label="Key name" htmlFor="pkey-name">
            <Input id="pkey-name" value={name} onChange={(e) => setName(e.target.value)} autoFocus />
          </Field>
          <Field label="API key" htmlFor="pkey-val">
            <Input id="pkey-val" type="password" autoComplete="off" placeholder="sk-…" value={key} onChange={(e) => setKey(e.target.value)} />
          </Field>
          {clients.length > 0 && (
            <Field label="Client scope" hint="Leave as all clients to share this key." htmlFor="pkey-scope">
              <Select value={scope} onValueChange={setScope}>
                <SelectTrigger id="pkey-scope" aria-label="Client scope">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="__all__">All clients (shared)</SelectItem>
                  {clients.map((c) => (
                    <SelectItem key={c} value={c}>
                      Only {c}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          )}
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
              await onSave(name.trim(), key.trim(), scope && scope !== '__all__' ? [scope] : [])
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
