import { current, navigate } from '../shell/router'

// ApiError is each failure of a call. Status 0 is no connection.
export class ApiError extends Error {
  readonly status: number
  readonly body: unknown // the JSON of the answer

  constructor(status: number, message: string, body?: unknown) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.body = body
  }
}

export type Query = Record<string, string | number | boolean | string[] | undefined>
export type CallOptions = { query?: Query; signal?: AbortSignal }

export function get<T>(path: `/v1/${string}`, o: CallOptions = {}): Promise<T> {
  return call<T>(path, { method: 'GET' }, o)
}

export function send<T>(
  method: 'POST' | 'PUT' | 'PATCH' | 'DELETE',
  path: `/v1/${string}`,
  body?: unknown,
  o: CallOptions = {},
): Promise<T> {
  const init: RequestInit = { method, headers: { 'Content-Type': 'application/json' } }
  if (body !== undefined) init.body = JSON.stringify(body)
  return call<T>(path, init, o)
}

// Gives the WebSocket URL of a stream route on the host of the page.
export function streamURL(path: `/v1/${string}`, query?: Query): string {
  const url = new URL(withQuery(path, query), location.href)
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  return url.href
}

export function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

// A list gives a repeated key. An undefined value gives no key.
function withQuery(path: string, query: Query = {}): string {
  const q = new URLSearchParams()
  for (const [key, value] of Object.entries(query)) {
    if (value === undefined) continue
    for (const v of Array.isArray(value) ? value : [value]) q.append(key, String(v))
  }
  const text = q.toString()
  return text ? `${path}?${text}` : path
}

async function call<T>(path: string, init: RequestInit, o: CallOptions): Promise<T> {
  if (o.signal) init.signal = o.signal
  // The daemon refuses a browser request with no such header. A page of another origin cannot set it.
  init.headers = { ...(init.headers as Record<string, string>), 'X-OverSire-CSRF': '1' }
  let res: Response
  let text: string
  try {
    res = await fetch(withQuery(path, o.query), init)
    text = await res.text()
  } catch (err) {
    if (err instanceof Error && err.name === 'AbortError') throw err
    throw new ApiError(0, errorText(err))
  }
  if (res.status === 204) return undefined as T
  let body: unknown
  try {
    body = JSON.parse(text)
  } catch {
    if (res.ok) throw new ApiError(res.status, 'The answer is not JSON.')
  }
  if (res.ok) return body as T
  // This browser has no access: it pairs again.
  if (res.status === 401 && current.peek().path !== 'pair') navigate('pair', { replace: true })
  const message = (body as { error?: unknown } | undefined)?.error
  throw new ApiError(res.status, typeof message === 'string' ? message : `HTTP ${res.status}`, body)
}
