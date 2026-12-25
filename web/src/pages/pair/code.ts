import { signal } from '@preact/signals'
import { ApiError, errorText, send } from '../../api/client'
import { movedHome } from '../../api/session'
import type { WebAccess, WebPair } from '../../api/wire/web'

const LENGTH = 6
const empty = (): string[] => Array<string>(LENGTH).fill('')

export type Step = 'code' | 'access' | 'ready'

// Pairing is the state of the three steps. It starts empty: the page never reads a code from its address,
// so a link cannot pair a browser.
export class Pairing {
  readonly step = signal<Step>('code')
  readonly digits = signal(empty())
  readonly access = signal<WebAccess>('full')
  readonly error = signal('')
  readonly sending = signal(false)

  // Puts typed or pasted text into field i and the fields after it. Gives the field for the focus.
  type(i: number, text: string): number {
    const typed = text.replace(/\D/g, '').slice(0, LENGTH)
    const digits = [...this.digits.peek()]
    const from = typed.length === LENGTH ? 0 : i
    if (typed === '') digits[i] = ''
    for (const [k, c] of [...typed].entries()) if (from + k < LENGTH) digits[from + k] = c
    this.digits.value = digits
    return typed === '' ? i : Math.min(from + typed.length, LENGTH - 1)
  }

  // Backspace in an empty field goes to the field before it.
  back(i: number): number | undefined {
    return this.digits.peek()[i] === '' && i > 0 ? i - 1 : undefined
  }

  // Enter and "Go on". Gives the first empty field when the code is not complete.
  async next(): Promise<number | undefined> {
    if (this.step.peek() === 'code') {
      const gap = this.digits.peek().indexOf('')
      if (gap >= 0) return gap
      this.error.value = ''
      this.step.value = 'access'
    } else if (this.step.peek() === 'access' && !this.sending.peek()) {
      await this.pair()
    }
    return undefined
  }

  private async pair(): Promise<void> {
    this.sending.value = true
    const body: WebPair = { code: this.digits.peek().join(''), access: this.access.peek() }
    try {
      await send('POST', '/v1/web/pair', body)
      this.step.value = 'ready'
    } catch (err) {
      if (movedHome(err)) return location.reload() // the start check shows the new home
      this.error.value = errorText(err)
      // A wrong or old code.
      if (err instanceof ApiError && err.status === 403) {
        this.digits.value = empty()
        this.step.value = 'code'
      }
    }
    this.sending.value = false
  }
}
