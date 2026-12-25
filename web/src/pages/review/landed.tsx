// What a merge put on the base branch.
import type {
  LandedRepo,
  ReviewDetail,
  ReviewLandedLink,
  ReviewPart,
  ReviewSummary,
} from '../../api/wire/review'
import { Button } from '../../ui/Button'
import { Loaded } from '../../ui/Loaded'
import { Section } from '../../ui/Section'
import { useDetail } from './api'
import { compareURL, count, diffCommand, hasRange, landedLink } from './model'
import { ArborLink, copyText } from './parts'

type RepoProps = { repo: LandedRepo; machine: string; url: string | undefined }

function Repo({ repo, machine, url }: RepoProps) {
  const link = landedLink(repo, machine)
  const compare = compareURL(repo)
  return (
    <li>
      <p>
        <b>{repo.name}</b> <span class="k">{link}</span>
      </p>
      {hasRange(repo) ? (
        <p class="s m">
          {count(repo.commits, 'commit')}, +{repo.added ?? 0} −{repo.removed ?? 0}.{' '}
          {repo.pushed ? `Also on origin/${repo.base}.` : 'Only local: not pushed.'}
        </p>
      ) : (
        <p class="s">The daemon has no range for this merge.{repo.reason && ` ${repo.reason}`}</p>
      )}
      <div class="f rv-wrap">
        {url && <ArborLink url={url} label="Open in Arbor" />}
        {hasRange(repo) && (
          <>
            <Button small onClick={() => void copyText(link, 'The link is copied')}>
              Copy the link
            </Button>
            <Button small onClick={() => void copyText(diffCommand(repo), 'The command is copied')}>
              Copy the git diff command
            </Button>
          </>
        )}
        {compare && (
          <a href={compare} target="_blank" rel="noopener noreferrer">
            Open on GitHub
          </a>
        )}
        <Button small kind="ghost" onClick={() => void copyText(repo.path, 'The path is copied')}>
          Copy the path
        </Button>
      </div>
    </li>
  )
}

type BlockProps = { summary: ReviewSummary; links: ReviewLandedLink[] }

function Block({ summary, links }: BlockProps) {
  if (summary.mode === 'pr') {
    return (
      <p class="f rv-wrap">
        <span>Merged on GitHub.</span>
        {summary.prs?.map((p) => (
          <a key={p.url} href={p.url} target="_blank" rel="noopener noreferrer">
            {p.repo} #{p.number}
          </a>
        ))}
      </p>
    )
  }
  if (!summary.landed?.length) return <p>The daemon has no range for this merge.</p>
  return (
    <ul class="rv-targets">
      {summary.landed.map((repo) => (
        <Repo
          key={repo.path}
          repo={repo}
          machine={summary.machine}
          url={links.find((l) => l.repo === repo.name && (l.item ?? summary.key) === summary.key)?.url}
        />
      ))}
    </ul>
  )
}

type PartProps = { part: ReviewPart; machine: string | undefined; links: ReviewLandedLink[] }

// One part of a folded review reads its own review: the parent row does not tell which part a repo is of.
function Part({ part, machine, links }: PartProps) {
  const detail = useDetail({ key: part.key, kind: 'code', machine, fold: false })
  return <Loaded of={detail}>{(d) => <Block summary={d.summary} links={links} />}</Loaded>
}

type Props = { detail: ReviewDetail; machine: string | undefined; links: ReviewLandedLink[] }

export function Landed({ detail, machine, links }: Props) {
  const { summary } = detail
  const merged = (p: ReviewPart) => p.state === 'merged' || p.mergedAt !== undefined
  if (summary.state !== 'merged' && !summary.parts?.some(merged)) return null
  return (
    <Section title="Merged">
      {!summary.parts && <Block summary={summary} links={links} />}
      {summary.parts?.map((p) => (
        <div key={p.key}>
          <h3 class="rv-part">{p.key}</h3>
          {merged(p) ? <Part part={p} machine={machine} links={links} /> : <p class="s m">Not merged.</p>}
        </div>
      ))}
    </Section>
  )
}
