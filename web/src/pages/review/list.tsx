// The list of the reviews of all machines: the tab "Review" of Work.
import type { NotPushed, ReviewSummary, ReviewsPage } from '../../api/wire/review'
import type { RouteProps } from '../../shell/registry'
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { useReviews } from './api'
import { ago, count, deskPath, listGroups, pushCommand, repoNames, rowMark, totals } from './model'
import { copyText } from './parts'
import './review.css'

function ReviewRow({ review }: { review: ReviewSummary }) {
  const mark = rowMark(review)
  const t = totals(review.repos)
  const facts = [
    mark.word,
    review.machine,
    repoNames(review.repos),
    review.kind === 'code' ? `+${t.added} −${t.removed}` : '',
    ago(review.readyAt ?? review.updatedAt, Date.now()),
  ]
  return (
    <Row
      id={`${review.machine}:${review.kind}:${review.key}`}
      to={deskPath(review)}
      title={review.title || review.key}
      k={review.key}
      state={mark.state}
      sub={facts.filter(Boolean).join(' · ')}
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
  // The path is last: a narrow screen cuts the end of the line.
  const facts = [
    entry.items?.join(', '),
    `${count(entry.ahead, 'commit')} ahead of origin/${entry.base}`,
    entry.machine,
    entry.root,
  ]
  return (
    <li class="row tall">
      <div class="two">
        <div>{entry.repo}</div>
        <div class="s m cut">{facts.filter(Boolean).join(' · ')}</div>
      </div>
      <Button small onClick={() => void copyText(pushCommand(entry), 'The push command is copied')}>
        Copy the push command
      </Button>
    </li>
  )
}

function ReviewList({ page }: { page: ReviewsPage }) {
  const groups = listGroups(page)
  return (
    <div class="rv">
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
          <Rows label={g.title}>
            {g.rows.map((r) => (
              <ReviewRow key={`${r.machine}:${r.kind}:${r.key}`} review={r} />
            ))}
          </Rows>
        </Section>
      ))}
      {page.notPushed.length > 0 && (
        <Section title="Merged and not pushed" count={page.notPushed.length}>
          <ul class="rows" aria-label="Merged and not pushed">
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
