// The sections Review, Epics and Notifications.
import { useLooks } from '../../../api/looks'
import type { ProjectReview } from '../../../api/wire/app-call'
import { Box } from '../../../ui/Box'
import { Link } from '../../../ui/Link'
import { Loaded } from '../../../ui/Loaded'
import { run, useProjectRead } from './data'
import { type SectionProps, SelectRow, SwitchRow, TextRow } from './parts'

const MODE_HELP = {
  local: 'You review the diff in Work, Review, and merge locally. Nothing is pushed.',
  pr: 'Agents push the branch and open a pull request. Your team reviews and merges there.',
}

export function Review({ project, local, set }: SectionProps) {
  const review = useProjectRead<ProjectReview>('project.review', project)
  const change = async (args: object) => {
    await run('project.setReview', { project, ...args })
    await review.reload()
  }
  return (
    <Loaded of={review}>
      {(r) => {
        const pr = r.effective === 'pr'
        const repos = r.repos.map((x) => x.repo ?? x.folder).join(', ')
        return (
          <>
            <div class="fm">
              <SelectRow
                label="Review in"
                help={r.mode === 'auto' ? `Auto. ${r.detected}` : MODE_HELP[r.mode]}
                value={r.mode}
                options={[
                  { value: 'auto', label: 'Auto' },
                  { value: 'local', label: 'In OverSire' },
                  { value: 'pr', label: 'Pull request' },
                ]}
                onChange={(mode) => void change({ mode })}
              />
              <div class="fr">
                <div class="grow">
                  Workspace
                  <p class="s m">{repos ? `Repositories: ${repos}.` : r.detected}</p>
                </div>
                <span class="n">{r.root ?? 'No workspace folder'}</span>
                <Link to={`project/${project.toLowerCase()}/settings/links`}>Change in Links</Link>
              </div>
              {pr && (
                <>
                  {r.repos.map((repo) => (
                    <TextRow
                      key={repo.folder}
                      label={
                        r.repos.length > 1 ? `Base branch of ${repo.repo ?? repo.folder}` : 'Base branch'
                      }
                      help={`The pull request goes into this branch. Empty uses the default branch on GitHub${repo.githubDefault ? `: ${repo.githubDefault}` : ''}.`}
                      value={repo.base ?? ''}
                      placeholder={repo.githubDefault ?? 'GitHub default'}
                      onSave={(base) => void change({ bases: { [repo.folder]: base } })}
                    />
                  ))}
                  <SelectRow
                    label="Merge method"
                    help="Ship uses this method when it merges the pull request."
                    value={r.merge}
                    options={[
                      { value: 'squash', label: 'Squash' },
                      { value: 'merge', label: 'Merge commit' },
                      { value: 'rebase', label: 'Rebase' },
                    ]}
                    onChange={(merge) => void change({ merge })}
                  />
                  <SwitchRow
                    label="Ship merges the pull request when CI passes"
                    help="Off: ship stops when CI passes, and a person merges on GitHub."
                    checked={r.shipMerges}
                    onChange={(shipMerges) => void change({ shipMerges })}
                  />
                  <SwitchRow
                    label="Remove the worktree after the merge"
                    help="OverSire sees the merged pull request, sets the item to Done, and deletes the worktree."
                    checked={r.cleanup}
                    onChange={(cleanup) => void change({ cleanup })}
                  />
                </>
              )}
              <SwitchRow
                label="Review sub-items in the parent"
                help={
                  pr
                    ? 'Only for a review in OverSire. In pull request mode, each item has one pull request.'
                    : 'Work, Review, shows one row for the parent, with the code of each sub-item.'
                }
                checked={!pr && local.foldSubitems !== false}
                disabled={pr}
                onChange={(on) => void set(['foldSubitems'], on)}
              />
            </div>
            <h3>What agents get</h3>
            <Box>
              <p class="n">{r.line}</p>
            </Box>
          </>
        )
      }}
    </Loaded>
  )
}

export function Epics({ project, local }: SectionProps) {
  return (
    <div class="fm">
      <SwitchRow
        label="Close an epic when all items are done"
        help="OverSire sets the epic to Done when its last item is done. It opens the epic again when an item opens or an open item is added. An epic with no items stays open."
        checked={local.closeDoneEpics !== false}
        onChange={(on) => void run('epic.autoClose', { project, on })}
      />
    </div>
  )
}

export function Notifications({ project }: SectionProps) {
  const looks = useLooks()
  const mute = async (muted: boolean) => {
    if (await run('project.setLook', { project, muted })) await looks.reload()
  }
  return (
    <div class="fm">
      <SwitchRow
        label="Mute this project"
        help="OverSire sends no notice for a muted project."
        checked={looks.data.value?.[project]?.muted ?? false}
        onChange={(on) => void mute(on)}
      />
    </div>
  )
}
