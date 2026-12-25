import { current, navigate } from '../shell/router'
import type { AppCallResult } from './wire/app-call'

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

const hex = (bytes: number): string =>
  Array.from(crypto.getRandomValues(new Uint8Array(bytes)), (b) => b.toString(16).padStart(2, '0')).join('')

// The trace of a load that a change caused, by the signal of the load.
export const causes = new WeakMap<AbortSignal, string>()
// The trace of what the user does now.
let act = hex(16)
export function newTrace(): void {
  act = hex(16)
}
export const userTrace = (): string => act

// The end of one call: "<METHOD> <path>" with no query, and the status. 0 is no connection.
export type CallEnd = { call: string; status: number; trace: string; error?: string }
let ended: (end: CallEnd) => void = () => {}
export function onCallEnd(fn: (end: CallEnd) => void): void {
  ended = fn
}

// The headers of each call. The daemon refuses a browser request with no CSRF header: a page of another origin
// cannot set it.
export function headers(more?: Record<string, string>, signal?: AbortSignal): Record<string, string> {
  const trace = (signal && causes.get(signal)) || act
  return { ...more, 'X-OverSire-CSRF': '1', traceparent: `00-${trace}-${hex(8)}-01` }
}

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

export type BatchCall = { as?: string; action: string; args: object }

// Makes many changes in one call (item.batch). The home stops after its time limit: the same id sends the rest.
export async function batch(calls: BatchCall[]): Promise<AppCallResult> {
  const args = { id: hex(16), calls }
  for (;;) {
    const r = await send<AppCallResult>('POST', '/v1/actions/item.batch', { args })
    if (!(r.data as { more?: boolean } | undefined)?.more) return r
  }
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
  const sent = headers(init.headers as Record<string, string>, o.signal)
  init.headers = sent
  const end = (status: number, error?: string): void => {
    const call = `${init.method} ${path.split('?')[0]}`
    const trace = sent.traceparent?.split('-')[1] ?? act
    ended({ call, status, trace, ...(error === undefined ? {} : { error }) })
  }
  let res: Response
  let text: string
  try {
    res = await fetch(withQuery(path, o.query), init)
    text = await res.text()
  } catch (err) {
    if (err instanceof Error && err.name === 'AbortError') throw err
    end(0, errorText(err))
    throw new ApiError(0, errorText(err))
  }
  if (res.status === 204) {
    end(204)
    return undefined as T
  }
  let body: unknown
  try {
    body = JSON.parse(text)
  } catch {
    if (res.ok) {
      end(res.status)
      throw new ApiError(res.status, 'The answer is not JSON.')
    }
  }
  if (res.ok) {
    end(res.status)
    return body as T
  }
  // This browser has no access: it pairs again.
  if (res.status === 401 && current.peek().path !== 'pair') navigate('pair', { replace: true })
  const message = (body as { error?: unknown } | undefined)?.error
  const why = typeof message === 'string' ? message : `HTTP ${res.status}`
  end(res.status, why)
  throw new ApiError(res.status, why, body)
}
