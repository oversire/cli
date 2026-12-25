import { Component, type ComponentChildren, createRef } from 'preact'
import { errorText } from '../api/client'
import { reporter } from '../api/report'
import { forget } from '../api/resource'
import { announce } from './announce'
import { Button } from './Button'
import { copy } from './LogView'
import { Status } from './Status'
import { StatusGlyph } from './StatusGlyph'
import { toast } from './toast'

const FIRST = 'h1, h2, h3, a[href], button, input, select, textarea, [tabindex]'
let cards = 0

// small is for a badge. page puts the card in the frame of a page.
type Props = { part: string; small?: boolean; page?: boolean; children: ComponentChildren }
type State = { failed: boolean; error?: unknown }
// The elements around the card, to find the part that takes its place.
type Around = { parent: Element; before: Element | null; after: Element | null }

// A throw of the children stops only this part: a card takes its place.
export class Boundary extends Component<Props, State> {
  override state: State = { failed: false }
  private readonly id = `stopped-${cards++}`
  private readonly title = createRef<HTMLHeadingElement>()
  private focused: Element | null = null
  private around: Around | undefined

  override componentDidCatch(error: unknown): void {
    // Before the card takes the place of the part. After a retry, the button is gone.
    if (!this.around) this.focused = document.activeElement
    this.around = undefined
    reporter.report('render', error, { part: this.props.part })
    announce(`A part of the page stopped: ${this.props.part}`)
    this.setState({ failed: true, error })
  }

  override componentDidUpdate(): void {
    if (!this.state.failed) {
      this.enter()
      return
    }
    // The focus was in the part. Without this, it falls to the body.
    if (this.focused && this.focused !== document.body && !this.focused.isConnected)
      this.title.current?.focus()
    this.focused = null
  }

  private retry(): void {
    const card = this.title.current?.closest('.stopped')
    const outer = this.props.page ? card?.parentElement : card
    const parent = outer?.parentElement
    if (outer && parent)
      this.around = { parent, before: outer.previousElementSibling, after: outer.nextElementSibling }
    this.focused = document.activeElement
    forget() // the old data can be the cause
    this.setState({ failed: false, error: undefined })
  }

  // Gives the focus to the first heading or control of the part that shows again.
  private enter(): void {
    const at = this.around
    this.around = undefined
    if (!at) return
    let first: Element | null = null
    let el = at.before ? at.before.nextElementSibling : at.parent.firstElementChild
    for (; el && el !== at.after && !first; el = el.nextElementSibling)
      first = el.matches(FIRST) ? el : el.querySelector(FIRST)
    // A part that still loads has none: the element around it keeps the place.
    first ??= at.parent
    if (!(first instanceof HTMLElement)) return
    if (first === at.parent || /^H\d$/.test(first.tagName)) first.tabIndex = -1
    first.focus()
  }

  private async copyReport(): Promise<void> {
    try {
      await copy(reporter.text(this.props.part, this.state.error))
      toast({ title: 'The report is copied', body: 'Paste it in a ticket or in a message.', state: 'pass' })
    } catch (err) {
      toast({ title: 'Not copied', body: errorText(err), state: 'fail' })
    }
  }

  render() {
    const { small, page, children } = this.props
    const { failed, error } = this.state
    if (!failed) return children
    if (small) return <StatusGlyph state="warn" label="Count not available" />
    const card = (
      <section class="note stopped" aria-labelledby={this.id}>
        <h2 id={this.id} ref={this.title} tabIndex={-1}>
          <Status state="fail">This part stopped</Status>
        </h2>
        <p>The other parts of the page work. OverSire has the report.</p>
        <p class="k s">{error instanceof Error ? error.message : String(error)}</p>
        <div class="f">
          <Button kind="main" small onClick={() => this.retry()}>
            Try again
          </Button>
          <Button small icon="copy" onClick={() => void this.copyReport()}>
            Copy report
          </Button>
        </div>
      </section>
    )
    return page ? <div class="pg">{card}</div> : card
  }
}
