// The page Approvals: the rules that answer a question for you. Each change sends the whole settings.
import { send } from '../../../api/client'
import type { ApprovalActivity, ApprovalRule, ApprovalSettings, AskGroup } from '../../../api/wire/approvals'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { act, useGet } from './api'
import { dateTime, options, plural } from './model'
import { Item, List, PickRow, SwitchRow, TextRow } from './parts'

const RULES: [ApprovalRule, string, string][] = [
  ['worktreeBash', 'Bash commands in worktree groups', 'Sessions in .wt folders, all projects.'],
  ['worktreeEdits', 'File edits in worktree groups', 'Edit and Write.'],
  ['testsBuilds', 'Tests and builds everywhere', 'swift test, go test, npm test and ./build.sh.'],
  ['allBash', 'All Bash commands', 'Each command that no rule below holds.'],
]

const GROUPS: [AskGroup, string, string][] = [
  ['push', 'Push and release', 'git push, gh release, a pushed tag, npm publish'],
  ['deploy', 'Deploy', 'npm run deploy, wrangler deploy, terraform apply'],
  ['merge', 'Merge', 'oversire review merge, gh pr merge'],
  ['deleteWork', 'Delete or reset work', 'rm outside the session folder, git reset --hard, git clean'],
  ['system', 'Change the system', 'sudo, brew install, launchctl'],
  ['secrets', 'Read secrets', '.env files, Keychain reads, bw-inject, infisical'],
]

const WAIT: Record<number, string> = { 30: '30 seconds', 60: '1 minute', 300: '5 minutes' }

const picks = (values: number[], label: (v: number) => string, current: number) =>
  options(
    values.map((v) => ({ value: String(v), label: label(v) })),
    String(current),
  )

const after = (sec: number) => (sec ? `After ${plural(sec / 60, 'minute')}` : 'At once')
const stop = (word: string) => (n: number) => (n ? `After ${plural(n, word)}` : 'No limit')

export function Approvals() {
  const settings = useGet<ApprovalSettings>('/v1/approvals/settings')
  const activity = useGet<ApprovalActivity>('/v1/approvals/activity')
  const used = (rule: ApprovalRule) => activity.data.value?.counts[rule] ?? 0
  return (
    <>
      <Loaded of={settings}>
        {(s) => {
          // The body holds the revision of the shown values: an old one is refused.
          const put = (part: Partial<ApprovalSettings>) =>
            void act(
              'Saved the approvals',
              () => send('PUT', '/v1/approvals/settings', { ...s, ...part }),
              settings,
            )
          // The values of a daemon with no such settings yet.
          const limit = s.afterLimit ?? { on: true, waitSec: 60, cap: 3, text: 'continue' }
          return (
            <>
              <Section title="Rules">
                <div class="fm">
                  <SwitchRow
                    label="Approve tool calls by rule"
                    checked={s.autoApprove}
                    onChange={(on) => put({ autoApprove: on })}
                  />
                  {RULES.map(([key, label, help]) => (
                    <SwitchRow
                      key={key}
                      label={label}
                      help={`${help} Used ${plural(used(key), 'time')} in 24 hours.`}
                      checked={s.rules[key]}
                      onChange={(on) => put({ rules: { ...s.rules, [key]: on } })}
                    />
                  ))}
                </div>
              </Section>
              <Section title="Always ask me">
                <div class="fm">
                  {GROUPS.map(([key, label, help]) => (
                    <SwitchRow
                      key={key}
                      label={label}
                      help={help}
                      checked={s.alwaysAsk[key]}
                      onChange={(on) => put({ alwaysAsk: { ...s.alwaysAsk, [key]: on } })}
                    />
                  ))}
                </div>
              </Section>
              <Section title="Keep going">
                <div class="fm">
                  <SwitchRow
                    label="Answer a “go on” question for me"
                    help="This tells the agent to go on."
                    checked={s.keepGoing.on}
                    onChange={(on) => put({ keepGoing: { ...s.keepGoing, on } })}
                  />
                  <PickRow
                    label="Answer"
                    value={String(s.keepGoing.afterSec)}
                    options={picks([0, 120, 300, 600], after, s.keepGoing.afterSec)}
                    onPick={(v) =>
                      put({ keepGoing: { ...s.keepGoing, afterSec: Number(v) as 0 | 120 | 300 | 600 } })
                    }
                  />
                  <TextRow
                    label="Reply"
                    placeholder="Yes, continue."
                    value={s.keepGoing.reply}
                    onSave={(reply) => put({ keepGoing: { ...s.keepGoing, reply } })}
                  />
                  <PickRow
                    label="Stop"
                    value={String(s.keepGoing.limit)}
                    options={picks([1, 3, 5, 0], stop('answer'), s.keepGoing.limit)}
                    onPick={(v) => put({ keepGoing: { ...s.keepGoing, limit: Number(v) as 0 | 1 | 3 | 5 } })}
                  />
                </div>
              </Section>
              <Section title="After a usage limit">
                <div class="fm">
                  <SwitchRow
                    label="Start again after a usage limit"
                    checked={limit.on}
                    onChange={(on) => put({ afterLimit: { ...limit, on } })}
                  />
                  <PickRow
                    label="Wait after the reset"
                    value={String(limit.waitSec)}
                    options={picks([30, 60, 300], (v) => WAIT[v] ?? `${v} seconds`, limit.waitSec)}
                    onPick={(v) => put({ afterLimit: { ...limit, waitSec: Number(v) as 30 | 60 | 300 } })}
                  />
                  <TextRow
                    label="Message"
                    placeholder="continue"
                    value={limit.text}
                    onSave={(text) => put({ afterLimit: { ...limit, text } })}
                  />
                  <PickRow
                    label="Stop"
                    value={String(limit.cap)}
                    options={picks([1, 3, 5], stop('message'), limit.cap)}
                    onPick={(v) => put({ afterLimit: { ...limit, cap: Number(v) as 1 | 3 | 5 } })}
                  />
                </div>
              </Section>
            </>
          )
        }}
      </Loaded>
      <Section title="Last 24 hours">
        <Loaded of={activity} empty={(d) => (d.recent.length ? undefined : 'No rule answered in 24 hours.')}>
          {({ recent }) => (
            <List label="Answers of the rules">
              {recent.map((e) => (
                <Item
                  key={e.id}
                  title={e.summary}
                  sub={[dateTime(String(e.at)), e.item].filter(Boolean).join(' · ')}
                />
              ))}
            </List>
          )}
        </Loaded>
      </Section>
    </>
  )
}
