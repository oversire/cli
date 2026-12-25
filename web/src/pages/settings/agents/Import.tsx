// Reads wrapper scripts of the home machine into accounts. Only a browser with full access can.
import { useState } from 'preact/hooks'
import { send } from '../../../api/client'
import type { Resource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { AgentAccountImportResult } from '../../../api/wire/agent-account'
import { Button } from '../../../ui/Button'
import { Checkbox } from '../../../ui/Checkbox'
import { Section } from '../../../ui/Section'
import { toast } from '../../../ui/toast'
import { failure, write } from './api'
import { plural } from './model'
import { FormError } from './parts'

const URL = '/v1/agent-accounts/import'

export function ImportScripts({ accounts }: { accounts: Resource<unknown> }) {
  const [scan, setScan] = useState<AgentAccountImportResult>()
  const [picked, setPicked] = useState<string[]>([])
  const [agents, setAgents] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  if (!canWrite.value) return null

  const look = async () => {
    setBusy(true)
    setError(undefined)
    try {
      const found = await send<AgentAccountImportResult>('POST', URL, { dryRun: true })
      setScan(found)
      setPicked(found.plan.scripts.filter((s) => !s.skipped && !s.exists).map((s) => s.script))
    } catch (err) {
      setError(failure(err))
    }
    setBusy(false)
  }
  const run = async () => {
    setBusy(true)
    setError(
      await write(
        '',
        async () => {
          const done = await send<AgentAccountImportResult>('POST', URL, {
            dryRun: false,
            from: picked,
            agents,
          })
          toast({
            title: `Imported ${plural(done.accounts.length, 'account')} and ${plural(done.agents.length, 'agent')}`,
            body: done.failed.map((f) => `${f.script}: ${f.error}`).join(' '),
            state: done.failed.length ? 'warn' : 'pass',
          })
          setScan(undefined)
        },
        accounts,
      ),
    )
    setBusy(false)
  }

  return (
    <Section
      title="Import wrapper scripts"
      end={
        <Button small disabled={busy} onClick={() => void look()}>
          {busy ? 'Looking' : 'Look for scripts'}
        </Button>
      }
    >
      <p class="s m">
        A script that sets the key or the address of a provider becomes an account. Its secret goes to the
        secret store of the home machine.
      </p>
      {scan && (
        <div class="ag-form">
          {!scan.plan.scripts.length && <p class="m">No script found.</p>}
          {scan.plan.scripts.map((s) => (
            <div key={s.script}>
              <Checkbox
                label={`${s.script} becomes ${s.account}`}
                disabled={!!s.skipped || s.exists}
                checked={picked.includes(s.script)}
                onChange={(on) =>
                  setPicked(on ? [...picked, s.script] : picked.filter((p) => p !== s.script))
                }
              />
              <p class="s m">
                {[s.path, s.provider, s.skipped, s.exists ? 'The account exists.' : '']
                  .filter(Boolean)
                  .join(' · ')}
              </p>
            </div>
          ))}
          {scan.plan.scripts.length > 0 && (
            <div class="f ag-bar">
              <Checkbox label="Make an agent for each script" checked={agents} onChange={setAgents} />
              <span class="grow" />
              <Button kind="main" disabled={busy || !picked.length} onClick={() => void run()}>
                Import
              </Button>
            </div>
          )}
        </div>
      )}
      <FormError text={error} />
    </Section>
  )
}
