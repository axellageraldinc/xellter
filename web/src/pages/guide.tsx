import * as React from 'react'
import { Link } from 'react-router-dom'
import {
  ArrowRight,
  BookOpen,
  Check,
  Code2,
  Copy,
  Info,
  KeyRound,
  Layers,
  Server,
  Terminal,
  Users,
} from 'lucide-react'
import { api } from '@/lib/api'
import type { ClientRow } from '@/lib/types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Field, Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Table, TBody, TD, TH, THead, TR } from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Page } from '@/components/shell'
import { useToast } from '@/components/ui/toast'

type ClientsPayload = { clients: ClientRow[] }

function cleanBaseUrl(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return 'https://xellter.example.com'
  return trimmed.replace(/\/+$/, '')
}

/** CodeBlock renders a monospace snippet with a label and one-click copy button. */
function CodeBlock({
  label,
  code,
  lang,
}: {
  label?: string
  code: string
  lang?: string
}) {
  const [copied, setCopied] = React.useState(false)
  const toast = useToast()

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(code)
      setCopied(true)
      toast.push(label ? `Copied ${label}` : 'Copied snippet')
      window.setTimeout(() => setCopied(false), 1800)
    } catch {
      toast.push('Could not copy to clipboard', 'bad')
    }
  }

  return (
    <div className="overflow-hidden rounded-md border border-border bg-surface-sunken">
      <div className="flex items-center justify-between gap-2 border-b border-border px-3 py-1.5">
        <div className="flex items-center gap-2 min-w-0">
          {label && <span className="truncate font-mono text-xs text-text-secondary">{label}</span>}
          {lang && <Badge tone="neutral">{lang}</Badge>}
        </div>
        <Button variant="ghost" size="sm" onClick={copy} aria-label={`Copy ${label || 'snippet'}`}>
          {copied ? <Check className="text-success" /> : <Copy />}
          <span>{copied ? 'Copied' : 'Copy'}</span>
        </Button>
      </div>
      <pre className="scroll-thin overflow-x-auto p-3.5 font-mono text-xs leading-relaxed text-text">
        <code>{code}</code>
      </pre>
    </div>
  )
}

/** SettingRow is a compact key/value row for GUI-configured apps (Cline, Cursor, etc.). */
function SettingRow({ label, value }: { label: string; value: string }) {
  const toast = useToast()
  return (
    <TR>
      <TD className="font-medium text-text-secondary">{label}</TD>
      <TD>
        <div className="flex items-center justify-between gap-2">
          <code className="mono break-all text-text">{value}</code>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={`Copy ${label}`}
            onClick={async () => {
              try {
                await navigator.clipboard.writeText(value)
                toast.push(`Copied ${label}`)
              } catch {
                toast.push('Could not copy to clipboard', 'bad')
              }
            }}
          >
            <Copy />
          </Button>
        </div>
      </TD>
    </TR>
  )
}

/** GuidePage documents how to set up xellter and connect coding harnesses or generic API clients. */
export function GuidePage() {
  const defaultOrigin = typeof window !== 'undefined' ? window.location.origin : 'https://xellter.example.com'
  const [baseUrlInput, setBaseUrlInput] = React.useState(defaultOrigin)
  const [modelName, setModelName] = React.useState('chat')
  const [apiKey, setApiKey] = React.useState('xl_your_client_key')
  const [clients, setClients] = React.useState<ClientRow[]>([])
  const [selectedPresetKey, setSelectedPresetKey] = React.useState('')

  React.useEffect(() => {
    api<ClientsPayload>('clients')
      .then((res) => {
        const list = res.clients ?? []
        setClients(list)
        for (const c of list) {
          if (c.names?.length) {
            const first = c.names[0].name
            setModelName(first)
            setSelectedPresetKey(`${c.name}::${first}`)
            break
          }
        }
      })
      .catch(() => {
        // Optional convenience: guide still works if clients fail to load.
      })
  }, [])

  const presetOptions = React.useMemo(() => {
    const out: { key: string; client: string; name: string }[] = []
    for (const c of clients) {
      for (const n of c.names ?? []) {
        out.push({ key: `${c.name}::${n.name}`, client: c.name, name: n.name })
      }
    }
    return out
  }, [clients])

  const base = cleanBaseUrl(baseUrlInput)
  const v1 = `${base}/v1`
  const model = modelName.trim() || 'chat'
  const key = apiKey.trim() || 'xl_your_client_key'

  // Coding harness snippets
  const openCodeConfig = `{
  "$schema": "https://opencode.ai/config.json",
  "provider": {
    "xellter": {
      "npm": "@ai-sdk/openai-compatible",
      "name": "xellter",
      "options": {
        "baseURL": "${v1}",
        "apiKey": "{env:XELLTER_API_KEY}"
      },
      "models": {
        "${model}": {
          "name": "xellter (${model})"
        }
      }
    }
  },
  "model": "xellter/${model}"
}`

  const openCodeEnv = `export XELLTER_API_KEY="${key}"
opencode`

  const claudeCodeEnv = `export ANTHROPIC_BASE_URL="${base}"
export ANTHROPIC_AUTH_TOKEN="${key}"
export ANTHROPIC_MODEL="${model}"
claude`

  const claudeCodeSettings = `{
  "env": {
    "ANTHROPIC_BASE_URL": "${base}",
    "ANTHROPIC_AUTH_TOKEN": "${key}",
    "ANTHROPIC_MODEL": "${model}",
    "ANTHROPIC_DEFAULT_SONNET_MODEL": "${model}",
    "ANTHROPIC_DEFAULT_HAIKU_MODEL": "${model}"
  }
}`

  const codexConfig = `model_provider = "xellter"
model = "${model}"

[model_providers.xellter]
name = "xellter"
base_url = "${v1}"
env_key = "XELLTER_API_KEY"
wire_api = "chat"`

  const codexEnv = `export XELLTER_API_KEY="${key}"
codex`

  const aiderCmd = `export OPENAI_API_BASE="${v1}"
export OPENAI_API_KEY="${key}"
aider --model openai/${model}`

  const continueConfig = `name: xellter
version: 1.0.0
schema: v1
models:
  - name: xellter (${model})
    provider: openai
    apiBase: ${v1}
    apiKey: ${key}
    model: ${model}`

  // Generic API & SDK snippets
  const curlChat = `curl ${v1}/chat/completions \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{
    "model": "${model}",
    "messages": [
      {"role": "user", "content": "Say hello in one sentence."}
    ]
  }'`

  const curlModels = `# List presets and allowed models for this client
curl ${v1}/models \\
  -H "Authorization: Bearer ${key}"

# Inspect a sticky session pin
curl "${v1}/session?session=my-session-1" \\
  -H "Authorization: Bearer ${key}"

# Gateway health check (no auth required)
curl ${base}/healthz`

  const pythonOpenAI = `from openai import OpenAI

client = OpenAI(
    base_url="${v1}",
    api_key="${key}",
)

resp = client.chat.completions.create(
    model="${model}",
    messages=[{"role": "user", "content": "Explain xellter in one sentence."}],
    # Optional: pass a stable session ID to keep sticky routing pinned
    extra_headers={"X-Xellter-Session": "session-123"},
)
print(resp.choices[0].message.content)`

  const nodeOpenAI = `import OpenAI from "openai";

const client = new OpenAI({
  baseURL: "${v1}",
  apiKey: process.env.XELLTER_API_KEY ?? "${key}",
});

const resp = await client.chat.completions.create(
  {
    model: "${model}",
    messages: [{ role: "user", content: "Explain xellter in one sentence." }],
  },
  {
    headers: { "X-Xellter-Session": "session-123" },
  },
);
console.log(resp.choices[0].message.content);`

  const anthropicSdk = `import Anthropic from "@anthropic-ai/sdk";

const client = new Anthropic({
  baseURL: "${base}",
  apiKey: process.env.XELLTER_API_KEY ?? "${key}",
});

const msg = await client.messages.create({
  model: "${model}",
  max_tokens: 1024,
  messages: [{ role: "user", content: "Hello from Anthropic SDK" }],
});
console.log(msg.content);`

  const geminiCurl = `curl "${base}/v1beta/models/${model}:generateContent" \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{
    "contents": [
      {"role": "user", "parts": [{"text": "Hello via Gemini v1beta"}]}
    ]
  }'`

  return (
    <Page
      title="Guide"
      subtitle="Set up providers and clients, then connect coding harnesses or any API client to xellter."
      actions={
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" size="sm" asChild>
            <Link to="/providers">
              <Server />
              Providers
            </Link>
          </Button>
          <Button variant="outline" size="sm" asChild>
            <Link to="/clients">
              <Users />
              Clients
            </Link>
          </Button>
        </div>
      }
    >
      <div className="space-y-6">
        {/* Live snippet configurator */}
        <Card>
          <CardHeader className="pb-3">
            <div>
              <CardTitle className="flex items-center gap-2">
                <BookOpen className="size-4 text-primary" />
                Snippet values
              </CardTitle>
              <CardDescription className="mt-1">
                Every config and command below updates live. Values stay in your browser only.
              </CardDescription>
            </div>
            <div className="hidden flex-wrap items-center gap-1.5 sm:flex">
              <a
                href="#quickstart"
                className="rounded-md px-2 py-1 text-xs font-medium text-text-secondary hover:bg-surface-hover hover:text-text"
              >
                Quickstart
              </a>
              <a
                href="#harnesses"
                className="rounded-md px-2 py-1 text-xs font-medium text-text-secondary hover:bg-surface-hover hover:text-text"
              >
                Coding harnesses
              </a>
              <a
                href="#generic-api"
                className="rounded-md px-2 py-1 text-xs font-medium text-text-secondary hover:bg-surface-hover hover:text-text"
              >
                Generic API &amp; SDKs
              </a>
              <a
                href="#reference"
                className="rounded-md px-2 py-1 text-xs font-medium text-text-secondary hover:bg-surface-hover hover:text-text"
              >
                Reference
              </a>
            </div>
          </CardHeader>
          <CardContent>
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
              <Field
                label="Gateway URL"
                htmlFor="guide-base-url"
                hint="Use your public domain, tailnet URL, or http://127.0.0.1:8480."
              >
                <Input
                  id="guide-base-url"
                  className="font-mono text-xs"
                  value={baseUrlInput}
                  onChange={(e) => setBaseUrlInput(e.target.value)}
                  placeholder="https://xellter.example.com"
                />
              </Field>

              <Field
                label="Model name (preset)"
                htmlFor="guide-model"
                hint="A preset name configured on your client (e.g. chat, code, fast)."
              >
                <div className="flex gap-2">
                  <Input
                    id="guide-model"
                    className="font-mono text-xs"
                    value={modelName}
                    onChange={(e) => {
                      setModelName(e.target.value)
                      setSelectedPresetKey('')
                    }}
                    placeholder="chat"
                  />
                  {presetOptions.length > 0 && (
                    <Select
                      value={selectedPresetKey}
                      onValueChange={(val) => {
                        setSelectedPresetKey(val)
                        const found = presetOptions.find((o) => o.key === val)
                        if (found) setModelName(found.name)
                      }}
                    >
                      <SelectTrigger className="w-36 shrink-0" aria-label="Pick an existing preset">
                        <SelectValue placeholder="Pick…" />
                      </SelectTrigger>
                      <SelectContent>
                        {presetOptions.map((o) => (
                          <SelectItem key={o.key} value={o.key}>
                            {o.client} / {o.name}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  )}
                </div>
              </Field>

              <Field
                label="Client key placeholder"
                htmlFor="guide-key"
                hint="Shown once when you create or rotate a client key."
              >
                <Input
                  id="guide-key"
                  className="font-mono text-xs"
                  value={apiKey}
                  onChange={(e) => setApiKey(e.target.value)}
                  placeholder="xl_your_client_key"
                />
              </Field>
            </div>
          </CardContent>
        </Card>

        {/* Section 1: Quickstart */}
        <section id="quickstart" className="scroll-mt-6 space-y-3">
          <div>
            <h2 className="text-base font-semibold tracking-tight text-text">1. Setting up xellter</h2>
            <p className="mt-0.5 text-sm text-text-muted">
              Four steps from a fresh install to routing requests through your own gateway.
            </p>
          </div>

          <div className="grid gap-4 md:grid-cols-2">
            <Card>
              <CardHeader className="pb-2">
                <div className="flex items-center gap-2.5">
                  <span className="flex size-6 shrink-0 items-center justify-center rounded-full bg-primary-soft text-xs font-semibold text-primary-text">
                    1
                  </span>
                  <CardTitle>Connect an upstream provider</CardTitle>
                </div>
                <Server className="size-4 text-text-muted" />
              </CardHeader>
              <CardContent className="space-y-3 text-sm text-text-secondary">
                <p>
                  Open <strong className="font-medium text-text">Providers</strong> and click{' '}
                  <strong className="font-medium text-text">Add provider</strong>. Choose the adapter that matches your
                  upstream (<code className="mono">OpenAI-compatible</code>, <code className="mono">OpenRouter</code>,{' '}
                  <code className="mono">Anthropic</code>, <code className="mono">Google Gemini</code>, or{' '}
                  <code className="mono">System One</code>), then add one or more API keys.
                </p>
                <p className="text-xs text-text-muted">
                  xellter probes each key automatically to detect allowed models, rate limits, pricing, and active promos.
                </p>
                <Button variant="outline" size="sm" asChild>
                  <Link to="/providers">
                    Go to Providers
                    <ArrowRight />
                  </Link>
                </Button>
              </CardContent>
            </Card>

            <Card>
              <CardHeader className="pb-2">
                <div className="flex items-center gap-2.5">
                  <span className="flex size-6 shrink-0 items-center justify-center rounded-full bg-primary-soft text-xs font-semibold text-primary-text">
                    2
                  </span>
                  <CardTitle>Create a client</CardTitle>
                </div>
                <KeyRound className="size-4 text-text-muted" />
              </CardHeader>
              <CardContent className="space-y-3 text-sm text-text-secondary">
                <p>
                  Open <strong className="font-medium text-text">Clients</strong> and click{' '}
                  <strong className="font-medium text-text">New client</strong>. Create one client per app or harness
                  (for example <code className="mono">opencode</code>, <code className="mono">claude-code</code>, or{' '}
                  <code className="mono">my-app</code>) and pick its <strong className="font-medium text-text">Purpose</strong>{' '}
                  (<code className="mono">Coding</code>, <code className="mono">Agentic</code>,{' '}
                  <code className="mono">General</code>, <code className="mono">Vision</code>, or{' '}
                  <code className="mono">Bulk</code>).
                </p>
                <p className="text-xs text-text-muted">
                  Copy the generated xellter key right away — it is displayed once and stored only as a hash. You can
                  rotate it anytime from the client page.
                </p>
                <Button variant="outline" size="sm" asChild>
                  <Link to="/clients">
                    Go to Clients
                    <ArrowRight />
                  </Link>
                </Button>
              </CardContent>
            </Card>

            <Card>
              <CardHeader className="pb-2">
                <div className="flex items-center gap-2.5">
                  <span className="flex size-6 shrink-0 items-center justify-center rounded-full bg-primary-soft text-xs font-semibold text-primary-text">
                    3
                  </span>
                  <CardTitle>Add model names (presets)</CardTitle>
                </div>
                <Layers className="size-4 text-text-muted" />
              </CardHeader>
              <CardContent className="space-y-2.5 text-sm text-text-secondary">
                <p>
                  Inside your client, add one or more <strong className="font-medium text-text">model names</strong>{' '}
                  (like <code className="mono">chat</code>, <code className="mono">code</code>, or{' '}
                  <code className="mono">fast</code>). That name is what your app sends in the{' '}
                  <code className="mono">model</code> field.
                </p>
                <ul className="list-disc space-y-1 pl-4 text-xs text-text-muted">
                  <li>
                    Pick an optimization: <strong className="text-text-secondary">Cheapest</strong>,{' '}
                    <strong className="text-text-secondary">Balanced</strong>,{' '}
                    <strong className="text-text-secondary">Best Quality</strong>, or{' '}
                    <strong className="text-text-secondary">Fastest</strong>.
                  </li>
                  <li>
                    Tick the models you want in the pool. Free and active-promo models join automatically unless unticked.
                  </li>
                  <li>
                    Keep <strong className="text-text-secondary">Sticky sessions</strong> on for chat/coding agents so
                    prompt caching stays warm on one model per conversation.
                  </li>
                </ul>
              </CardContent>
            </Card>

            <Card>
              <CardHeader className="pb-2">
                <div className="flex items-center gap-2.5">
                  <span className="flex size-6 shrink-0 items-center justify-center rounded-full bg-primary-soft text-xs font-semibold text-primary-text">
                    4
                  </span>
                  <CardTitle>Point your app at xellter</CardTitle>
                </div>
                <Terminal className="size-4 text-text-muted" />
              </CardHeader>
              <CardContent className="space-y-2.5 text-sm text-text-secondary">
                <p>
                  Configure your tool or SDK with your xellter base URL, client API key, and preset name:
                </p>
                <div className="space-y-1.5 rounded-md border border-border bg-surface-sunken p-3 font-mono text-xs">
                  <div className="flex flex-wrap justify-between gap-2">
                    <span className="text-text-muted">OpenAI-compatible base</span>
                    <span className="text-text">{v1}</span>
                  </div>
                  <div className="flex flex-wrap justify-between gap-2">
                    <span className="text-text-muted">Anthropic / Gemini base</span>
                    <span className="text-text">{base}</span>
                  </div>
                  <div className="flex flex-wrap justify-between gap-2">
                    <span className="text-text-muted">Model</span>
                    <span className="text-text">{model}</span>
                  </div>
                </div>
                <p className="text-xs text-text-muted">
                  xellter ranks your pool deterministically, fails over automatically before the first byte on errors or
                  slow starts, and compresses tool output with RTK.
                </p>
              </CardContent>
            </Card>
          </div>
        </section>

        {/* Section 1.5: Installing xellter (OS-specific) */}
        <section id="install" className="scroll-mt-6 space-y-3">
          <div>
            <h2 className="text-base font-semibold tracking-tight text-text">Install xellter</h2>
            <p className="mt-0.5 text-sm text-text-muted">
              Pick your operating system for download and setup instructions.
            </p>
          </div>

          <Card>
            <CardContent className="pt-5">
              <Tabs defaultValue="linux">
                <div className="scroll-thin overflow-x-auto pb-1">
                  <TabsList className="w-max">
                    <TabsTrigger value="linux">Linux</TabsTrigger>
                    <TabsTrigger value="macos">macOS</TabsTrigger>
                    <TabsTrigger value="windows">Windows 11</TabsTrigger>
                  </TabsList>
                </div>

                {/* Linux */}
                <TabsContent value="linux" className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="primary">systemd</Badge>
                    <Badge tone="neutral">amd64 / arm64</Badge>
                    <span className="text-xs text-text-muted">
                      xellter is a single Go binary. Download it, place it on <code className="mono">/usr/local/bin</code>,
                      and run it as a systemd service.
                    </span>
                  </div>
                  <CodeBlock
                    label="shell"
                    lang="bash"
                    code={`# Download the latest release
curl -fsSL https://github.com/wongjava/xellter/releases/latest/download/xellter-linux-amd64 -o /tmp/xellter
sudo install -m 0755 /tmp/xellter /usr/local/bin/xellter

# Create a config file
sudo tee /etc/xellter.yaml > /dev/null <<'EOF'
data_dir: /var/lib/xellter
listen: ":8480"
EOF

# Create a systemd service
sudo tee /etc/systemd/system/xellter.service > /dev/null <<'EOF'
[Unit]
Description=xellter gateway
After=network.target

[Service]
Type=simple
ExecStart=/usr/local/bin/xellter -c /etc/xellter.yaml
Restart=on-failure
User=xellter

[Install]
WantedBy=multi-user.target
EOF

# Enable and start
sudo systemctl daemon-reload
sudo systemctl enable --now xellter
sudo systemctl status xellter`}
                  />
                  <p className="text-xs text-text-muted">
                    After install, open <code className="mono">http://127.0.0.1:8480</code> (or your public domain) to
                    configure providers and clients through the web panel.
                  </p>
                </TabsContent>

                {/* macOS */}
                <TabsContent value="macos" className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="primary">Homebrew / manual</Badge>
                    <Badge tone="neutral">Intel / Apple Silicon</Badge>
                    <span className="text-xs text-text-muted">
                      Run xellter directly or via Homebrew. For background operation, use launchd or simply keep the
                      terminal session open.
                    </span>
                  </div>
                  <CodeBlock
                    label="shell"
                    lang="bash"
                    code={`# Option A: Homebrew (if a tap is available)
brew install wongjava/tap/xellter

# Option B: manual download
curl -fsSL https://github.com/wongjava/xellter/releases/latest/download/xellter-darwin-amd64 -o /usr/local/bin/xellter
chmod +x /usr/local/bin/xellter

# Run it
xellter -c ~/xellter.yaml`}
                  />
                  <p className="text-xs text-text-muted">
                    To keep xellter running in the background, create a launchd plist at{' '}
                    <code className="mono">~/Library/LaunchAgents/com.wongjava.xellter.plist</code> or run it inside a
                    terminal multiplexer (tmux / screen). Then open{' '}
                    <code className="mono">http://127.0.0.1:8480</code> to configure providers and clients.
                  </p>
                </TabsContent>

                {/* Windows 11 */}
                <TabsContent value="windows" className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="primary">WSL2 / PowerShell</Badge>
                    <Badge tone="neutral">amd64</Badge>
                    <span className="text-xs text-text-muted">
                      The simplest path on Windows 11 is WSL2 (Windows Subsystem for Linux), which lets you run the
                      Linux binary natively. A direct Windows build is also available.
                    </span>
                  </div>
                  <CodeBlock
                    label="PowerShell (admin)"
                    lang="powershell"
                    code={`# Option A: via WSL2 (recommended)
wsl --install
wsl --distribution Ubuntu
# Inside WSL, follow the Linux steps above

# Option B: direct Windows binary
Invoke-WebRequest -Uri "https://github.com/wongjava/xellter/releases/latest/download/xellter-windows-amd64.exe" -OutFile "$env:USERPROFILE\\xellter.exe"
& "$env:USERPROFILE\\xellter.exe" -c "$env:USERPROFILE\\xellter.yaml"`}
                  />
                  <p className="text-xs text-text-muted">
                    After starting xellter, open <code className="mono">http://127.0.0.1:8480</code> in your browser to
                    configure providers and clients through the web panel. If you use WSL2, the gateway is reachable
                    from Windows at <code className="mono">http://localhost:8480</code> or your WSL IP address.
                  </p>
                </TabsContent>
              </Tabs>
            </CardContent>
          </Card>
        </section>

        {/* Section 2: Coding Harnesses */}
        <section id="harnesses" className="scroll-mt-6 space-y-3">
          <div>
            <h2 className="text-base font-semibold tracking-tight text-text">2. Coding harnesses</h2>
            <p className="mt-0.5 text-sm text-text-muted">
              Ready-to-paste configurations for popular AI coding agents and editor extensions.
            </p>
          </div>

          <Card>
            <CardContent className="pt-5">
              <Tabs defaultValue="opencode">
                <div className="scroll-thin overflow-x-auto pb-1">
                  <TabsList className="w-max">
                    <TabsTrigger value="opencode">OpenCode</TabsTrigger>
                    <TabsTrigger value="claude-code">Claude Code</TabsTrigger>
                    <TabsTrigger value="codex">Codex CLI</TabsTrigger>
                    <TabsTrigger value="cline">Cline / Roo Code</TabsTrigger>
                    <TabsTrigger value="aider">Aider</TabsTrigger>
                    <TabsTrigger value="continue">Continue</TabsTrigger>
                    <TabsTrigger value="cursor">Cursor</TabsTrigger>
                  </TabsList>
                </div>

                {/* OpenCode */}
                <TabsContent value="opencode" className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="primary">OpenAI-compatible</Badge>
                    <Badge tone="neutral">/v1/chat/completions</Badge>
                    <span className="text-xs text-text-muted">
                      Add xellter as a custom provider in <code className="mono">~/.config/opencode/opencode.json</code>{' '}
                      (or project-level <code className="mono">opencode.json</code>).
                    </span>
                  </div>
                  <CodeBlock label="~/.config/opencode/opencode.json" lang="json" code={openCodeConfig} />
                  <CodeBlock label="shell" lang="bash" code={openCodeEnv} />
                  <p className="text-xs text-text-muted">
                    Add as many entries under <code className="mono">models</code> as you have presets on your xellter
                    client (for example <code className="mono">code</code>, <code className="mono">fast</code>,{' '}
                    <code className="mono">review</code>) and switch between them inside OpenCode with{' '}
                    <code className="mono">/models</code>.
                  </p>
                </TabsContent>

                {/* Claude Code */}
                <TabsContent value="claude-code" className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="primary">Anthropic native</Badge>
                    <Badge tone="neutral">/v1/messages</Badge>
                    <Badge tone="success">Auto session pin</Badge>
                  </div>
                  <p className="text-sm text-text-secondary">
                    Claude Code speaks Anthropic’s native <code className="mono">/v1/messages</code> API. Point{' '}
                    <code className="mono">ANTHROPIC_BASE_URL</code> at the xellter root (without{' '}
                    <code className="mono">/v1</code>) and pass your client key in{' '}
                    <code className="mono">ANTHROPIC_AUTH_TOKEN</code>.
                  </p>
                  <CodeBlock label="shell (one-off session)" lang="bash" code={claudeCodeEnv} />
                  <CodeBlock label="~/.claude/settings.json (persistent)" lang="json" code={claudeCodeSettings} />
                  <div className="flex items-start gap-2.5 rounded-md border border-border bg-surface-muted/60 p-3 text-xs text-text-secondary">
                    <Info className="mt-0.5 size-4 shrink-0 text-primary" />
                    <div className="space-y-1">
                      <p>
                        <strong className="font-medium text-text">Pool tip:</strong> Because Claude Code calls{' '}
                        <code className="mono">/v1/messages</code>, make sure your preset’s pool contains models from an
                        upstream that supports the Anthropic Messages API (such as Anthropic native, or an upstream
                        exposing <code className="mono">/v1/messages</code>).
                      </p>
                      <p>
                        <strong className="font-medium text-text">Sticky sessions:</strong> xellter automatically reads{' '}
                        <code className="mono">X-Claude-Code-Session-Id</code>, so each Claude Code conversation stays
                        pinned to the same model.
                      </p>
                    </div>
                  </div>
                </TabsContent>

                {/* Codex CLI */}
                <TabsContent value="codex" className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="primary">OpenAI-compatible</Badge>
                    <Badge tone="neutral">/v1/chat/completions or /v1/responses</Badge>
                    <span className="text-xs text-text-muted">
                      Configure a custom model provider in <code className="mono">~/.codex/config.toml</code>.
                    </span>
                  </div>
                  <CodeBlock label="~/.codex/config.toml" lang="toml" code={codexConfig} />
                  <CodeBlock label="shell" lang="bash" code={codexEnv} />
                  <p className="text-xs text-text-muted">
                    Use <code className="mono">wire_api = "chat"</code> for the broadest compatibility across providers.
                    Switch to <code className="mono">wire_api = "responses"</code> if every model in your preset pool
                    supports the OpenAI Responses API (<code className="mono">/v1/responses</code>).
                  </p>
                </TabsContent>

                {/* Cline / Roo Code */}
                <TabsContent value="cline" className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="primary">OpenAI-compatible</Badge>
                    <Badge tone="neutral">VS Code extension</Badge>
                    <span className="text-xs text-text-muted">
                      Open Cline or Roo Code settings and fill in the fields below.
                    </span>
                  </div>
                  <div className="overflow-hidden rounded-md border border-border">
                    <Table>
                      <THead>
                        <TR>
                          <TH className="w-48">Setting</TH>
                          <TH>Value</TH>
                        </TR>
                      </THead>
                      <TBody>
                        <SettingRow label="API Provider" value="OpenAI Compatible" />
                        <SettingRow label="Base URL" value={v1} />
                        <SettingRow label="API Key" value={key} />
                        <SettingRow label="Model ID" value={model} />
                      </TBody>
                    </Table>
                  </div>
                  <p className="text-xs text-text-muted">
                    Set the client’s <strong className="text-text-secondary">Purpose</strong> to{' '}
                    <code className="mono">Coding</code> or <code className="mono">Agentic</code> in xellter so tool-calling
                    models rank at the top.
                  </p>
                </TabsContent>

                {/* Aider */}
                <TabsContent value="aider" className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="primary">OpenAI-compatible</Badge>
                    <Badge tone="neutral">CLI</Badge>
                    <span className="text-xs text-text-muted">
                      Prefix the model name with <code className="mono">openai/</code> so Aider routes through{' '}
                      <code className="mono">OPENAI_API_BASE</code>.
                    </span>
                  </div>
                  <CodeBlock label="shell" lang="bash" code={aiderCmd} />
                </TabsContent>

                {/* Continue */}
                <TabsContent value="continue" className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="primary">OpenAI-compatible</Badge>
                    <Badge tone="neutral">VS Code / JetBrains</Badge>
                    <span className="text-xs text-text-muted">
                      Add xellter to <code className="mono">~/.continue/config.yaml</code>.
                    </span>
                  </div>
                  <CodeBlock label="~/.continue/config.yaml" lang="yaml" code={continueConfig} />
                </TabsContent>

                {/* Cursor */}
                <TabsContent value="cursor" className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="primary">OpenAI-compatible</Badge>
                    <Badge tone="neutral">Editor settings</Badge>
                    <span className="text-xs text-text-muted">
                      Open <strong className="text-text">Settings → Models</strong> in Cursor.
                    </span>
                  </div>
                  <div className="overflow-hidden rounded-md border border-border">
                    <Table>
                      <THead>
                        <TR>
                          <TH className="w-56">Setting</TH>
                          <TH>Value</TH>
                        </TR>
                      </THead>
                      <TBody>
                        <SettingRow label="OpenAI API Key" value={key} />
                        <SettingRow label="Override OpenAI Base URL" value={v1} />
                        <SettingRow label="Custom Model Name" value={model} />
                      </TBody>
                    </Table>
                  </div>
                  <p className="text-xs text-text-muted">
                    Enable the custom model name and make sure your xellter endpoint is reachable from Cursor’s backend
                    if using a hosted mode (use your public HTTPS domain rather than <code className="mono">localhost</code>).
                  </p>
                </TabsContent>
              </Tabs>
            </CardContent>
          </Card>
        </section>

        {/* Section 3: Generic API & SDKs */}
        <section id="generic-api" className="scroll-mt-6 space-y-3">
          <div>
            <h2 className="text-base font-semibold tracking-tight text-text">3. Generic API &amp; SDKs</h2>
            <p className="mt-0.5 text-sm text-text-muted">
              Drop-in examples for any app, script, or SDK that accepts a custom base URL and API key.
            </p>
          </div>

          <Card>
            <CardContent className="pt-5">
              <Tabs defaultValue="curl">
                <div className="scroll-thin overflow-x-auto pb-1">
                  <TabsList className="w-max">
                    <TabsTrigger value="curl">cURL</TabsTrigger>
                    <TabsTrigger value="python">Python (OpenAI)</TabsTrigger>
                    <TabsTrigger value="node">Node / TypeScript</TabsTrigger>
                    <TabsTrigger value="anthropic">Anthropic SDK</TabsTrigger>
                    <TabsTrigger value="gemini">Gemini v1beta</TabsTrigger>
                  </TabsList>
                </div>

                <TabsContent value="curl" className="space-y-4">
                  <CodeBlock label="POST /v1/chat/completions" lang="bash" code={curlChat} />
                  <CodeBlock label="Discovery & diagnostics" lang="bash" code={curlModels} />
                </TabsContent>

                <TabsContent value="python" className="space-y-4">
                  <CodeBlock label="example.py" lang="python" code={pythonOpenAI} />
                </TabsContent>

                <TabsContent value="node" className="space-y-4">
                  <CodeBlock label="example.ts" lang="typescript" code={nodeOpenAI} />
                </TabsContent>

                <TabsContent value="anthropic" className="space-y-4">
                  <p className="text-xs text-text-muted">
                    Works with both <code className="mono">@anthropic-ai/sdk</code> and the Python{' '}
                    <code className="mono">anthropic</code> package. Set <code className="mono">baseURL</code> to the
                    xellter root (without <code className="mono">/v1</code>).
                  </p>
                  <CodeBlock label="anthropic.ts" lang="typescript" code={anthropicSdk} />
                </TabsContent>

                <TabsContent value="gemini" className="space-y-4">
                  <p className="text-xs text-text-muted">
                    xellter proxies <code className="mono">/v1beta/models/&lt;preset&gt;:generateContent</code> and{' '}
                    <code className="mono">:streamGenerateContent</code>. Authenticate with{' '}
                    <code className="mono">Authorization: Bearer</code> or <code className="mono">x-api-key</code>.
                  </p>
                  <CodeBlock label="POST /v1beta/models/:generateContent" lang="bash" code={geminiCurl} />
                </TabsContent>
              </Tabs>
            </CardContent>
          </Card>
        </section>

        {/* Section 4: Reference */}
        <section id="reference" className="scroll-mt-6 space-y-3">
          <div>
            <h2 className="text-base font-semibold tracking-tight text-text">4. Endpoints, headers &amp; routing</h2>
            <p className="mt-0.5 text-sm text-text-muted">
              Quick reference for authentication, supported paths, session pinning, and debugging headers.
            </p>
          </div>

          <div className="grid gap-4 lg:grid-cols-2">
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="flex items-center gap-2">
                  <Code2 className="size-4 text-text-muted" />
                  Supported endpoints
                </CardTitle>
              </CardHeader>
              <CardContent className="px-0 pb-2">
                <Table>
                  <THead>
                    <TR>
                      <TH>Path</TH>
                      <TH>Purpose</TH>
                    </TR>
                  </THead>
                  <TBody>
                    <TR>
                      <TD className="mono text-xs">POST /v1/chat/completions</TD>
                      <TD className="text-xs text-text-secondary">OpenAI-compatible chat (streaming &amp; non-streaming)</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">POST /v1/responses</TD>
                      <TD className="text-xs text-text-secondary">OpenAI Responses API</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">POST /v1/messages</TD>
                      <TD className="text-xs text-text-secondary">Anthropic native Messages API</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">POST /v1beta/models/&lt;name&gt;:generateContent</TD>
                      <TD className="text-xs text-text-secondary">Google Gemini native API</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">POST /v1/embeddings</TD>
                      <TD className="text-xs text-text-secondary">Embeddings presets</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">POST /v1/images/*, /v1/audio/*, /v1/videos/*</TD>
                      <TD className="text-xs text-text-secondary">Image, speech, transcription, and video presets</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">GET /v1/models</TD>
                      <TD className="text-xs text-text-secondary">List client presets &amp; pool models</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">GET /v1/session?session=&lt;id&gt;</TD>
                      <TD className="text-xs text-text-secondary">Inspect the current sticky pin for a session</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">GET /healthz</TD>
                      <TD className="text-xs text-text-secondary">Gateway health, catalog age, and log status</TD>
                    </TR>
                  </TBody>
                </Table>
              </CardContent>
            </Card>

            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="flex items-center gap-2">
                  <Terminal className="size-4 text-text-muted" />
                  Headers &amp; behavior
                </CardTitle>
              </CardHeader>
              <CardContent className="px-0 pb-2">
                <Table>
                  <THead>
                    <TR>
                      <TH>Header</TH>
                      <TH>Role</TH>
                    </TR>
                  </THead>
                  <TBody>
                    <TR>
                      <TD className="mono text-xs">Authorization: Bearer &lt;key&gt;</TD>
                      <TD className="text-xs text-text-secondary">Standard client auth (OpenAI / generic)</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">x-api-key: &lt;key&gt;</TD>
                      <TD className="text-xs text-text-secondary">Alternate client auth (Anthropic SDK / Claude Code)</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">X-Xellter-Session</TD>
                      <TD className="text-xs text-text-secondary">
                        Pin a conversation to one model. Also reads <code className="mono">X-Session-Id</code>,{' '}
                        <code className="mono">X-Claude-Code-Session-Id</code>, or <code className="mono">prompt_cache_key</code>.
                      </TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">X-Xellter-Model</TD>
                      <TD className="text-xs text-text-secondary">Response header: actual upstream model that answered</TD>
                    </TR>
                    <TR>
                      <TD className="mono text-xs">X-Xellter-Attempt / Attempts</TD>
                      <TD className="text-xs text-text-secondary">Response headers: which attempt succeeded &amp; total tried</TD>
                    </TR>
                  </TBody>
                </Table>
                <div className="px-5 pt-3 pb-3 text-xs leading-relaxed text-text-muted">
                  <strong className="font-medium text-text-secondary">Good to know:</strong> You can request either a
                  preset name (routed automatically) or an exact model ID that is already inside one of your client’s
                  pools. Prompts and responses are never logged — only metadata (tokens, cost, latency, status).
                </div>
              </CardContent>
            </Card>
          </div>
        </section>
      </div>
    </Page>
  )
}
