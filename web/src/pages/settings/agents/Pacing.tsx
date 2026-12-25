// Pacing: automatic work waits when an account goes too fast. "Stop at" is 100 % minus the reserve.
import { send } from '../../../api/client'
import type { PacePage, PaceReserve, PaceSettings } from '../../../api/wire/pace'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { act, useGet } from './api'
import { type Opt, options, paceChoice, withPaceChoice } from './model'
import { PickRow, SwitchRow } from './parts'

const stopAt = (reserve: number) => `${100 - reserve}%`

const stops = (reserves: number[], current: number): Opt[] =>
  options(
    reserves.map((r) => ({ value: String(r), label: stopAt(r) })),
    String(current),
  )

const STATES: Record<string, string> = {
  on_pace: 'On pace',
  ahead: 'Ahead of pace',
  at_reserve: 'At the stop',
  off: 'Not paced',
  unread: 'No limits read',
  failed: 'The read failed',
}

const WINDOWS: [keyof PaceReserve, string, number[]][] = [
  ['fiveHour', 'Stop at, 5 hours', [0, 5, 10, 20, 30, 50]],
  ['week', 'Stop at, week', [0, 10, 20]],
  ['month', 'Stop at, month', [0, 10, 20]],
]

const APPLIES = [
  ['runs', 'Pace runs'],
  ['autopilot', 'Pace the autopilot'],
  ['delegated', 'Pace delegated tickets'],
] as const

export function Pacing() {
  const page = useGet<PacePage>('/v1/pace')
  return (
    <Section title="Pacing">
      <Loaded of={page}>
        {({ settings: s, accounts }) => {
          // The body holds the revision of the shown values: an old one is refused.
          const put = (part: Partial<PaceSettings>) =>
            void act('Saved the pacing', () => send('PUT', '/v1/pace/settings', { ...s, ...part }), page)
          return (
            <div class="fm">
              <SwitchRow
                label="Pace automatic work"
                help="Runs, autopilot and delegated tickets wait when an account goes too fast. Your own sessions are never held."
                checked={s.on}
                onChange={(on) => put({ on })}
              />
              {WINDOWS.map(([key, label, reserves]) => (
                <PickRow
                  key={key}
                  label={label}
                  help="No new automatic work starts on an account above this use."
                  value={String(s.reserve[key])}
                  options={stops(reserves, s.reserve[key])}
                  onPick={(v) => put({ reserve: { ...s.reserve, [key]: Number(v) } })}
                />
              ))}
              <PickRow
                label="Margin"
                help="New starts wait when use is ahead of the even pace by more than this."
                value={String(s.margin)}
                options={options(
                  [
                    { value: '5', label: '5 points' },
                    { value: '10', label: '10 points' },
                    { value: '0', label: '0 points (strict)' },
                  ],
                  String(s.margin),
                )}
                onPick={(v) => put({ margin: Number(v) })}
              />
              <PickRow
                label="At the stop"
                value={s.atReserve}
                options={[
                  { value: 'park', label: 'Park workers at their next safe point' },
                  { value: 'hold', label: 'Hold new starts only' },
                ]}
                onPick={(v) => put({ atReserve: v as PaceSettings['atReserve'] })}
              />
              <PickRow
                label="Wake parked workers"
                value={s.wake}
                options={[
                  { value: 'pace', label: 'When the account is on pace' },
                  { value: 'reset', label: 'At the reset of the window' },
                ]}
                onPick={(v) => put({ wake: v as PaceSettings['wake'] })}
              />
              {APPLIES.map(([key, label]) => (
                <SwitchRow
                  key={key}
                  label={label}
                  checked={s.applies[key]}
                  onChange={(on) => put({ applies: { ...s.applies, [key]: on } })}
                />
              ))}
              {accounts.map((a) => {
                const choice = paceChoice(s, a.account)
                return (
                  <PickRow
                    key={a.account}
                    label={`Pacing of ${a.harness} ${a.plan ?? ''} …${a.account.slice(-4)}`}
                    help={STATES[a.state] ?? a.state}
                    value={choice}
                    options={options(
                      [
                        { value: 'follow', label: 'As above' },
                        { value: 'off', label: 'Off' },
                        ...[30, 40, 50].map((r) => ({ value: String(r), label: `Stop at ${stopAt(r)}` })),
                      ],
                      choice,
                    )}
                    onPick={(v) => put(withPaceChoice(s, a.account, v))}
                  />
                )
              })}
            </div>
          )
        }}
      </Loaded>
    </Section>
  )
}
