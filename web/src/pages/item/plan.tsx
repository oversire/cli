// The Plan tab: the plan that waits for a review, else the plan of the description.
import { canWrite } from '../../api/session'
import type { ReviewDetail } from '../../api/wire/review'
import type { ItemView } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { Box } from '../../ui/Box'
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { Markdown } from '../../ui/Markdown'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { deskPath } from '../review/model'
import { pictures } from '../work-kit/reads'
import { run, useItem, useReview } from './data'
import { planPart, planWaits } from './model'

function lookOf({ summary }: ReviewDetail) {
  if (summary.approval) return { state: 'pass' as const, word: 'This plan is approved', waits: false }
  if (planWaits(summary)) return { state: 'you' as const, word: 'This plan waits for you', waits: true }
  return { state: 'plan' as const, word: 'This plan is in review', waits: false }
}

function Reviewed({ detail }: { detail: ReviewDetail }) {
  const look = lookOf(detail)
  return (
    <div class="it-main">
      <Box>
        <div class="f it-wrap">
          <Status state={look.state}>{look.word}</Status>
          <span class="grow" />
          <LinkButton kind={look.waits ? 'main' : 'default'} small to={deskPath(detail.summary)}>
            Review the plan
          </LinkButton>
        </div>
      </Box>
      {detail.plan?.blocks.map((b) => (
        <Section key={b.id} title={b.heading || 'Introduction'}>
          <Markdown text={b.markdown} />
        </Section>
      ))}
    </div>
  )
}

function Written({ item, changed }: { item: ItemView; changed(): void }) {
  const plan = planPart(item.body)
  if (plan)
    return (
      <div class="it-main">
        <Markdown text={plan} image={pictures(item.images)} />
      </div>
    )
  return (
    <div class="it-main">
      <p class="empty">This item has no plan.</p>
      {canWrite.value && item.group !== 'done' && (
        <div>
          <Button kind="main" onClick={() => void run('session.plan', { keys: [item.key] }, changed)}>
            Plan it
          </Button>
        </div>
      )}
    </div>
  )
}

export function PlanTab({ params }: RouteProps) {
  const key = params.key ?? ''
  const read = useItem(key)
  const review = useReview(key, 'plan')
  const item = read.data.value
  if (!item) return null
  return (
    <Loaded of={review}>
      {(detail) =>
        detail?.plan ? (
          <Reviewed detail={detail} />
        ) : (
          <Written item={item} changed={() => void read.reload()} />
        )
      }
    </Loaded>
  )
}
