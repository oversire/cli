// The page of one pull request.
import { canWrite } from '../../api/session'
import type { PullRow } from '../../api/wire/ci'
import type { RouteProps } from '../../shell/registry'
import { Button } from '../../ui/Button'
import { Facts } from '../../ui/Facts'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { Markdown } from '../../ui/Markdown'
import { Menu, type MenuItem } from '../../ui/Menu'
import { PageHead } from '../../ui/PageHead'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import type { StatusKind } from '../../ui/StatusGlyph'
import { duration } from '../../ui/stripLayout'
import { Tag } from '../../ui/Tag'
import { copyLink, copyText } from '../runs/actions'
import { useData } from '../runs/data'
import { RunDialogs } from '../runs/dialogs'
import { ciPath, githubMark } from '../runs/model'
import { approve, closePull, deleteBranch, fix, PullDialogs, show } from './actions'
import { checkRuns, pull } from './data'
import { age, type Checks, checkState, decision, isOpen, pullPath, size } from './model'

function menu(pr: PullRow): MenuItem[] {
  const write = canWrite.value
  const open = isOpen(pr)
  const items: (MenuItem | false)[] = [
    write &&
      open &&
      !pr.mine && { label: 'Request changes…', icon: 'note', run: () => show('pr.requestChanges', pr) },
    write && { label: 'Comment…', icon: 'note', run: () => show('pr.comment', pr) },
    write && open && { label: 'Close', icon: 'x', risk: true, run: () => void closePull(pr) },
    write && !open && { label: 'Delete branch', icon: 'x', risk: true, run: () => void deleteBranch(pr) },
    write && 'separator',
    { label: 'Copy link', icon: 'link', run: () => void copyLink(pullPath(pr)) },
    { label: 'Copy the branch', icon: 'branch', run: () => void copyText(pr.head, 'The branch is copied') },
    {
      label: 'Copy the checkout command',
      icon: 'term',
      run: () => void copyText(`gh pr checkout ${pr.number} --repo ${pr.repo}`, 'The command is copied'),
    },
    { label: 'Open on GitHub', icon: 'link', run: () => void window.open(pr.url, '_blank', 'noopener') },
  ]
  return items.filter((i): i is MenuItem => Boolean(i))
}

// A failed check gives "Ask an agent" in the place of "Merge".
function MainAction({ pr, checks }: { pr: PullRow; checks: Checks }) {
  const { failed, state } = checks
  if (failed)
    return (
      <Button kind="main" onClick={() => fix(pr, failed)}>
        Ask an agent to fix it
      </Button>
    )
  if (pr.draft) return null
  return (
    <Button kind={state === 'pass' ? 'main' : 'default'} icon="merge" onClick={() => show('pr.merge', pr)}>
      Merge
    </Button>
  )
}

function Actions({ pr, checks }: { pr: PullRow; checks: Checks | undefined }) {
  const write = canWrite.value && isOpen(pr)
  return (
    <>
      {write && checks && <MainAction pr={pr} checks={checks} />}
      {write && !pr.mine && pr.review !== 'APPROVED' && (
        <Button onClick={() => void approve(pr)}>Approve</Button>
      )}
      {pr.item && <LinkButton to={`item/${pr.item}/changes`}>Review</LinkButton>}
      <Menu trigger={<IconButton icon="more" label="More actions" />} items={menu(pr)} />
    </>
  )
}

function stateMark(pr: PullRow): [StatusKind, string] {
  if (pr.state === 'MERGED') return ['pass', 'Merged']
  if (pr.state === 'CLOSED') return ['stop', 'Closed']
  return pr.draft ? ['plan', 'Draft'] : ['idle', 'Open']
}

function Side({ pr }: { pr: PullRow }) {
  const [state, word] = stateMark(pr)
  const review = pr.draft ? '' : decision(pr)
  const link = canWrite.value ? (
    <Button small onClick={() => show('item.link', pr)}>
      Link an item
    </Button>
  ) : (
    'None'
  )
  return (
    <aside class="run-side">
      <Facts
        items={[
          { term: 'State', value: <Status state={state}>{word}</Status> },
          ...(review ? [{ term: 'Review', value: review }] : []),
          {
            term: 'Item',
            value: pr.item ? (
              <Link to={`item/${pr.item}`} class="k">
                {pr.item}
              </Link>
            ) : (
              link
            ),
          },
          ...(size(pr) ? [{ term: 'Change', value: size(pr) }] : []),
          { term: 'Branch', value: <span class="run-name">{pr.head}</span> },
          { term: 'Into', value: <span class="run-name">{pr.base}</span> },
        ]}
      />
      <p>
        <a href={`${pr.url}/files`} target="_blank" rel="noopener noreferrer">
          Files on GitHub
        </a>
      </p>
    </aside>
  )
}

function CheckList({ repo, checks }: { repo: string; checks: Checks }) {
  return (
    <Section title="Checks" count={checks.runs.length}>
      {checks.runs.length === 0 && <p class="m">This head has no check.</p>}
      {checks.runs.length > 0 && (
        <Rows label="Checks">
          {checks.runs.map((run) => {
            const mark = githubMark(run.status, run.conclusion)
            return (
              <Row
                key={run.id}
                id={run.id}
                to={ciPath(repo, run.id)}
                title={run.workflow || run.name}
                state={mark.state}
                sub={mark.word}
                end={
                  run.durationS ? <span class="s m run-time">{duration(run.durationS * 1000)}</span> : null
                }
              />
            )
          })}
        </Rows>
      )}
    </Section>
  )
}

function Body({ pr, checks }: { pr: PullRow; checks: Checks | undefined }) {
  return (
    <div class="run-cols">
      <div class="run-main">
        {pr.labels && (
          <div class="run-units">
            {pr.labels.map((l) => (
              <Tag key={l}>{l}</Tag>
            ))}
          </div>
        )}
        {pr.body ? <Markdown text={pr.body} /> : <p class="m">This pull request has no text.</p>}
        {checks && <CheckList repo={pr.repo} checks={checks} />}
      </div>
      <Side pr={pr} />
    </div>
  )
}

function answer(pr: PullRow) {
  return (
    <>
      {pr.repo}#{pr.number} by {pr.author}, <span class="k">{pr.head}</span> into{' '}
      <span class="k">{pr.base}</span>. Changed {age(pr.updatedAt, Date.now())}.
    </>
  )
}

const MISSING = 'OverSire does not have this pull request.'

export function PullPage({ params }: RouteProps) {
  const repo = `${params.org}/${params.repo}`
  const number = Number(params.number)
  const r = useData(pull(repo, number))
  const pr = r.data.value
  const head = pr?.headSha ? { repo, sha: pr.headSha } : pr && { repo, branch: pr.head }
  const runs = useData(checkRuns(head ? [head] : [])).data.value
  const checks = pr && runs ? checkState(pr, runs) : undefined
  return (
    <div class="pg">
      <PageHead
        title={pr === null ? MISSING : (pr?.title ?? `${repo}#${number}`)}
        crumb={[{ to: 'prs', label: 'Pull requests' }]}
        {...(pr ? { answer: answer(pr), actions: <Actions pr={pr} checks={checks} /> } : {})}
      />
      <Loaded of={r}>
        {(data) =>
          data ? (
            <Body pr={data} checks={checks} />
          ) : (
            <p>
              <a href={`https://github.com/${repo}/pull/${number}`} target="_blank" rel="noopener noreferrer">
                Open {repo}#{number} on GitHub
              </a>
            </p>
          )
        }
      </Loaded>
      <PullDialogs />
      <RunDialogs />
    </div>
  )
}
