/** The formatting helpers the panel uses everywhere. */

/** money formats a canonical USD amount cleanly. */
export function money(usd: number | null | undefined): string {
  if (usd == null) return '—'
  if (usd === 0) return '$0'
  const abs = Math.abs(usd)
  const sign = usd < 0 ? '-' : ''
  if (abs >= 100) return sign + '$' + Math.round(abs).toLocaleString('en-US')
  if (abs >= 1) return sign + '$' + abs.toFixed(2)
  if (abs >= 0.01) return sign + '$' + abs.toFixed(3).replace(/0+$/, '').replace(/\.$/, '')
  return sign + '$' + abs.toFixed(4).replace(/0+$/, '').replace(/\.$/, '')
}

/** num formats a count with thin separators. */
export function num(n: number | null | undefined): string {
  return (n ?? 0).toLocaleString('en-US')
}

/** ms formats a duration in milliseconds: "850 ms" below one second, "11.1 s" from there on. */
export function ms(n: number | null | undefined): string {
  if (!n) return '—'
  return n < 1000 ? Math.round(n) + ' ms' : (n / 1000).toFixed(1) + ' s'
}

/** human turns a number of seconds into a short phrase. */
export function human(s: number): string {
  if (s < 90) return Math.round(s) + ' s'
  if (s < 5400) return Math.round(s / 60) + ' min'
  if (s < 172800) return Math.round(s / 3600) + ' h'
  return Math.round(s / 86400) + ' days'
}

/** ago says how long ago a moment was. */
export function ago(t: string | undefined | null): string {
  if (!t || t.startsWith('0001')) return 'never'
  return human(Math.max(0, (Date.now() - new Date(t).getTime()) / 1000)) + ' ago'
}

/** left says how long is left until a moment. */
export function left(t: string | undefined | null): string {
  if (!t || t.startsWith('0001')) return ''
  const s = (new Date(t).getTime() - Date.now()) / 1000
  return s <= 0 ? '' : human(s)
}

/** ctx formats a context window: 1.0M, 512k, 0. */
export function ctx(n: number): string {
  if (!n) return '—'
  if (n >= 1e6) return (n / 1e6).toFixed(1).replace(/\.0$/, '') + 'M'
  return Math.round(n / 1e3) + 'k'
}

/** pl makes a count read as a phrase: "1 key", "3 keys". */
export function pl(n: number, word: string): string {
  return `${n} ${word}${n === 1 ? '' : 's'}`
}

/** secs formats a wait given in milliseconds: 0.8 s, 12 s. */
export function secs(ms: number): string {
  if (!ms) return '—'
  const s = ms / 1000
  return (s < 10 ? s.toFixed(1) : Math.round(s).toString()) + ' s'
}

/** localTime formats a moment (unix milliseconds) in the browser's local timezone. */
export function localTime(ms: number): string {
  const p = Object.fromEntries(
    new Intl.DateTimeFormat('en-GB', {
      day: '2-digit',
      month: 'short',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hourCycle: 'h23',
    })
      .formatToParts(new Date(ms))
      .map((x) => [x.type, x.value]),
  )
  return `${p.day} ${p.month} ${p.hour}:${p.minute}:${p.second}`
}

/** when says when a moment (unix milliseconds) was, relative to now. */
export function when(ms: number): string {
  const s = Math.max(0, (Date.now() - ms) / 1000)
  return human(s) + ' ago'
}
