import { useRef, useState } from 'preact/hooks'
import { canWrite } from '../../../api/session'
import type { VendorAccountRow, VendorCatalog, VendorField, VendorKind } from '../../../api/wire/app-call'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { Facts } from '../../../ui/Facts'
import { Field } from '../../../ui/Field'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Select } from '../../../ui/Select'
import { Status, type StatusKind } from '../../../ui/Status'
import { TextInput } from '../../../ui/TextInput'
import { act, runAction, useAction, write } from '../agents/api'
import { FormError } from '../agents/parts'
import { HomeOnly } from '../frame/HomeOnly'
import { Cloud } from './Cloud'
import { saveAccount } from './model'

const STATES: Record<VendorAccountRow['state'], { state: StatusKind; word: string }> = {
  ok: { state: 'pass', word: 'Connected' },
  failed: { state: 'fail', word: 'Failed' },
  checking: { state: 'run', word: 'Checks' },
  notChecked: { state: 'idle', word: 'Not checked' },
}
const SECRETS: Record<VendorAccountRow['secret'], string> = {
  set: 'Set',
  missing: 'Not set',
  gh: 'From the gh login',
  none: 'Not needed',
}

type Editing = { row?: VendorAccountRow }

function FieldInput({ field, row }: { field: VendorField; row: VendorAccountRow | undefined }) {
  const secret = field.kind === 'secret'
  if (field.kind === 'choice') {
    return (
      <Select
        name={field.key}
        value={row?.values[field.key] ?? field.choices?.[0] ?? ''}
        options={(field.choices ?? []).map((c) => ({ value: c, label: c }))}
      />
    )
  }
  return (
    <TextInput
      name={field.key}
      type={(secret ? 'password' : field.kind === 'url' ? 'url' : 'text') as 'text'}
      autocomplete="off"
      // A secret has no value from the daemon. An empty field keeps the stored one.
      defaultValue={secret ? '' : (row?.values[field.key] ?? '')}
      placeholder={secret && row ? 'Unchanged' : ''}
      required={!field.optional && !(secret && row)}
    />
  )
}

type FormProps = Editing & { kinds: VendorKind[]; onClose(): void; done(): Promise<unknown> }

function AccountForm({ kinds, row, onClose, done }: FormProps) {
  const [provider, setProvider] = useState(row?.provider ?? kinds[0]?.provider ?? '')
  const [error, setError] = useState<string>()
  const [busy, setBusy] = useState(false)
  const form = useRef<HTMLFormElement>(null)
  const kind = kinds.find((k) => k.provider === provider)

  const save = async () => {
    const elements = form.current?.elements
    if (!kind || !elements) return
    const inputs = Object.fromEntries(
      kind.fields.map((f) => [f.key, (elements.namedItem(f.key) as HTMLInputElement | null) ?? undefined]),
    )
    setBusy(true)
    const failed = await write('Account saved', () =>
      saveAccount(kind, inputs, row?.id, (args) => runAction('vendorAccount.add', args)),
    )
    await done()
    if (failed) {
      setError(failed)
      setBusy(false)
    } else onClose()
  }

  return (
    <Dialog title={row ? `Edit ${row.displayName}` : 'Add a vendor account'} onClose={onClose} width={460}>
      <form
        ref={form}
        class="secret"
        onSubmit={(e) => {
          e.preventDefault()
          void save()
        }}
      >
        {!row && (
          <Field label="Vendor">
            <Select
              value={provider}
              options={kinds.map((k) => ({ value: k.provider, label: k.name }))}
              onChange={(e) => setProvider(e.currentTarget.value)}
            />
          </Field>
        )}
        {kind?.fields.map((f) => (
          <Field
            key={`${provider}:${f.key}`}
            label={f.label}
            {...((f.help || f.kind === 'secret') && {
              hint: f.help ?? 'It goes to the secret store of the home machine.',
            })}
          >
            <FieldInput field={f} row={row} />
          </Field>
        ))}
        <FormError text={error} />
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={busy || !canWrite.value}>
            {busy ? 'Checks' : 'Test and save'}
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

export function Vendors() {
  const catalog = useAction<VendorCatalog>('vendor.catalog')
  const list = useAction<VendorAccountRow[]>('vendorAccount.list')
  const [editing, setEditing] = useState<Editing>()
  // The daemon takes a new account of a tracker only. The GitHub accounts follow the repository picker, and
  // the account of a built-in vendor always exists.
  const kinds = (catalog.data.value?.vendors ?? []).filter(
    (v) => v.layer === 'tracker' && !v.auth.includes('builtin'),
  )
  const off = !canWrite.value

  const remove = async (row: VendorAccountRow) => {
    const yes = await ask({
      title: `Remove ${row.displayName}?`,
      body: 'OverSire deletes its token from the secret store of the home machine.',
      yes: 'Remove',
      risk: true,
    })
    if (yes) await act('', () => runAction('vendorAccount.remove', { account: row.id }), list)
  }

  const facts = (row: VendorAccountRow) => {
    const kind = catalog.data.value?.vendors.find((v) => v.provider === row.provider)
    return [
      { term: 'Account', value: row.user || row.id },
      ...Object.entries(row.values).map(([key, value]) => ({
        term: kind?.fields.find((f) => f.key === key)?.label ?? key,
        value: value.replaceAll(',', ', '),
      })),
      { term: 'Token', value: SECRETS[row.secret] },
      ...(row.projects.length ? [{ term: 'Projects', value: row.projects.join(', ') }] : []),
      ...(row.live ? [{ term: 'Updates', value: row.live }] : []),
    ]
  }

  return (
    <>
      <Loaded of={list} empty={(rows) => (rows.length ? undefined : 'No vendor account yet.')}>
        {(rows) => (
          <>
            {rows.map((row) => (
              <Section
                key={`${row.layer}:${row.id}`}
                title={row.displayName}
                end={
                  !row.auth.includes('builtin') && (
                    <Status state={STATES[row.state].state}>{STATES[row.state].word}</Status>
                  )
                }
              >
                <FormError text={row.error} />
                <Facts items={facts(row)} />
                <div class="f gen-acts">
                  {!row.auth.includes('builtin') && (
                    <Button
                      small
                      disabled={off}
                      aria-label={`Check ${row.displayName}`}
                      onClick={() =>
                        void act('', () => runAction('vendorAccount.check', { account: row.id }), list)
                      }
                    >
                      Check
                    </Button>
                  )}
                  {row.layer === 'tracker' && row.secret !== 'none' && (
                    <HomeOnly>
                      <Button
                        small
                        disabled={off || !catalog.data.value}
                        aria-label={`Edit ${row.displayName}`}
                        onClick={() => setEditing({ row })}
                      >
                        Edit
                      </Button>
                      <Button
                        small
                        kind="risk"
                        disabled={off}
                        aria-label={`Remove ${row.displayName}`}
                        onClick={() => void remove(row)}
                      >
                        Remove
                      </Button>
                    </HomeOnly>
                  )}
                </div>
              </Section>
            ))}
          </>
        )}
      </Loaded>
      <div class="f gen-acts">
        <HomeOnly>
          <Button icon="plus" disabled={off || !kinds.length} onClick={() => setEditing({})}>
            Add a vendor
          </Button>
        </HomeOnly>
      </div>
      <p class="s m">
        GitHub uses the login of the gh program. Run gh auth login on the home machine. Its accounts follow
        the repository picker.
      </p>
      <Cloud />
      {editing && (
        <AccountForm
          {...editing}
          kinds={kinds}
          done={() => list.reload()}
          onClose={() => setEditing(undefined)}
        />
      )}
    </>
  )
}
