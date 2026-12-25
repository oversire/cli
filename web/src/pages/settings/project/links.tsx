import { canWrite } from '../../../api/session'
import type { ProjectLinks } from '../../../api/wire/app-call'
import { Button } from '../../../ui/Button'
import { Loaded } from '../../../ui/Loaded'
import { SettingRow } from '../frame/SettingRow'
import { useSettings } from '../frame/useSettings'
import { run, useProjectRead } from './data'
import { linkSuggestions } from './model'
import { CanWrite, type SectionProps, SelectRow, TextRow } from './parts'

type Sessions = { openIn: 'tab' | 'workspace' }

export function Links({ project, row }: SectionProps) {
  const links = useProjectRead<ProjectLinks>('project.links', project)
  const sessions = useProjectRead<Sessions>('project.sessions', project)
  const repos = useSettings('repos').book.data.value?.value.repos as string[] | undefined
  const set = async (change: object) => {
    const done = await run('project.setLinks', { project, ...change })
    await links.reload()
    return done
  }
  const openIn = async (value: string) => {
    await run('project.setSessions', { project, openIn: value })
    await sessions.reload()
  }
  return (
    <Loaded of={links}>
      {(l) => {
        const suggested = linkSuggestions(
          { identifier: project, name: row?.name ?? project },
          repos ?? [],
          l.github,
          l.missing,
        )
        return (
          <div class="fm">
            <div class="fr">
              <div class="grow">
                Organizations and repositories
                <p class="s m">
                  A link is an icon source. It also maps runs and pull requests to this project.
                </p>
              </div>
              <ul class="pset-links" aria-label="Links">
                {l.github.map((g) => (
                  <li key={g} class="tag">
                    <span class="n">{g}</span>
                    <CanWrite>
                      <button
                        type="button"
                        aria-label={`Remove ${g}`}
                        onClick={() => void set({ remove: [g] })}
                      >
                        ×
                      </button>
                    </CanWrite>
                  </li>
                ))}
                {!l.github.length && <li class="s m">No links</li>}
              </ul>
            </div>
            <SettingRow label="Add a link">
              {(control) => (
                <form
                  class="f pset-add"
                  onSubmit={async (e) => {
                    e.preventDefault()
                    const form = e.currentTarget
                    const link = (form.elements.namedItem('link') as HTMLInputElement).value.trim()
                    if (link && (await set({ add: [link] }))) form.reset()
                  }}
                >
                  <input {...control} name="link" type="text" class="inp" placeholder="org or owner/repo" />
                  <Button type="submit" disabled={control.disabled}>
                    Link
                  </Button>
                </form>
              )}
            </SettingRow>
            {suggested.length > 0 && canWrite.value && (
              <div class="fr">
                <div class="grow">
                  Suggested
                  <p class="s m">Repositories of the workspace folder, and names that match this project.</p>
                </div>
                <div class="f pset-wrap">
                  {suggested.map((g) => (
                    <Button key={g} small onClick={() => void set({ add: [g] })}>
                      + {g}
                    </Button>
                  ))}
                </div>
              </div>
            )}
            <TextRow
              label="Orca workspace"
              help="The main workspace folder of the project, on the home machine."
              value={l.root ?? ''}
              placeholder={`~/Projects/${project.toLowerCase()}`}
              onSave={(root) => void set({ root })}
            />
            <SelectRow
              label="Sessions open in"
              help="A tab: one tab for each epic in the workspace, one pane for each session. The code goes to the group .wt/{key}."
              value={sessions.data.value?.openIn ?? 'tab'}
              disabled={!sessions.data.value}
              options={[
                { value: 'tab', label: 'Tab in the main workspace' },
                { value: 'workspace', label: 'Own Orca workspace' },
              ]}
              onChange={(v) => void openIn(v)}
            />
            <TextRow
              label="Branch name"
              help="For new sessions. Placeholders: {key}, {KEY}, {slug}, {title}."
              value={l.branchTemplate ?? ''}
              placeholder="{key}/{slug}"
              onSave={(branchTemplate) => void set({ branchTemplate })}
            />
          </div>
        )
      }}
    </Loaded>
  )
}
