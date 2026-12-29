// The list of the reviews of all machines: the tab "Review" of Work.
import type { NotPushed, ReviewSummary, ReviewsPage } from '../../api/wire/review'
import type { RouteProps } from '../../shell/registry'
import { Button } from '../../ui/Button'
import { keyWidth } from '../../ui/columns'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { age } from '../work-kit/item'
import { useReviews } from './api'
import { count, deskPath, listGroups, pushCommand, repoNames, rowMark, totals } from './model'
import { copyText } from './parts'
import './review.css'

// A column cuts a long text, so the text is also its tooltip.
const cut = (text: string) => <span title={text}>{text}</span>

// The items of a change that is not pushed. The first key, and the number of the others.
const itemKeys = ([first = '', ...more]: string[] = []) => (more.length ? `${first} +${more.length}` : first)

function ReviewRow({ review }: { review: ReviewSummary }) {
  const mark = rowMark(review)
  const t = totals(review.repos)
  return (
    <Row
      id={`${review.machine}:${review.kind}:${review.key}`}
      to={deskPath(review)}
      title={review.title || review.key}
      k={review.key}
      state={mark.state}
      cells={[
        cut(mark.word),
        cut(repoNames(review.repos)),
        cut(review.machine),
        review.kind === 'code' && `+${t.added} −${t.removed}`,
        <span class="age fact">{age(review.readyAt ?? review.updatedAt, new Date())}</span>,
      ]}
      actions={
        <LinkButton small to={deskPath(review)}>
          Review
        </LinkButton>
      }
      showActions
    />
  )
}

function Unpushed({ entry }: { entry: NotPushed }) {
  return (
    <li class="row">
      <span class="lead" />
      <span class="k" title={entry.items?.join(', ')}>
        {itemKeys(entry.items)}
      </span>
      <div class="two">
        <div class="title" title={entry.root}>
          {entry.repo}
        </div>
      </div>
      <span class="cell s m">
        <span class="fact" title={`${count(entry.ahead, 'commit')} ahead of origin/${entry.base}`}>
          {count(entry.ahead, 'commit')} ahead
        </span>
      </span>
      <span class="cell s m">{cut(entry.root.split('/').at(-1) ?? '')}</span>
      <span class="cell s m">{cut(entry.machine ?? '')}</span>
      <span class="cell" />
      <span class="cell" />
      <span class="act">
        <Button
          small
          aria-label={`Copy the push command of ${entry.repo}`}
          title="Copy the push command"
          onClick={() => void copyText(pushCommand(entry), 'The push command is copied')}
        >
          Copy
        </Button>
      </span>
    </li>
  )
}

function ReviewList({ page }: { page: ReviewsPage }) {
  const groups = listGroups(page)
  const keys = [
    ...groups.flatMap((g) => g.rows.map((r) => r.key)),
    ...page.notPushed.map((n) => itemKeys(n.items)),
  ]
  return (
    <div class="rv" style={{ '--k': keyWidth(keys) }}>
      {page.machines?.map(
        (m) =>
          m.error && (
            <div key={m.machine} class="note">
              <Status state="warn">{m.machine}</Status>
              <span class="grow">{m.error}</span>
            </div>
          ),
      )}
      {groups.length === 0 && page.notPushed.length === 0 && <p class="empty">Nothing to review</p>}
      {groups.map((g) => (
        <Section key={g.id} title={g.title} count={g.rows.length}>
          <Rows label={g.title} cols="review">
            {g.rows.map((r) => (
              <ReviewRow key={`${r.machine}:${r.kind}:${r.key}`} review={r} />
            ))}
          </Rows>
        </Section>
      ))}
      {page.notPushed.length > 0 && (
        <Section title="Merged and not pushed" count={page.notPushed.length}>
          <ul class="rows cols c-review" aria-label="Merged and not pushed">
            {page.notPushed.map((n) => (
              <Unpushed key={`${n.machine}:${n.root}:${n.repo}`} entry={n} />
            ))}
          </ul>
        </Section>
      )}
    </div>
  )
}

export function ReviewTab(_: RouteProps) {
  const reviews = useReviews(false)
  return <Loaded of={reviews}>{(page) => <ReviewList page={page} />}</Loaded>
}
