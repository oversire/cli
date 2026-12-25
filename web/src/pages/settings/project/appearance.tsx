import { useLooks } from '../../../api/looks'
import { useResource } from '../../../api/resource'
import type { ProjectTrackerSettings } from '../../../api/wire/project-look'
import { Button } from '../../../ui/Button'
import { ProjectMark } from '../../../ui/ProjectMark'
import { SettingRow } from '../frame/SettingRow'
import { hasUpload, png128, putUpload, removeUpload, run, save } from './data'
import { COLORS, iconChoices } from './model'
import { CanWrite, type SectionProps, SelectRow, SwitchRow } from './parts'

type Props = SectionProps & { settings: ProjectTrackerSettings | undefined }

export function Appearance({ project, row, tracker, local, settings }: Props) {
  const looks = useLooks()
  const upload = useResource(`pset-upload:${project}`, (signal) => hasUpload(project, signal), {
    projectLooks: true,
  })
  const look = looks.data.value?.[project]
  const name = row?.name ?? project
  const hue = look?.color ?? local.color ?? 'var(--sky)'
  const setLook = async (change: object) => {
    if (await run('project.setLook', { project, ...change })) await looks.reload()
  }
  const changed = async () => {
    await Promise.all([looks.reload(), upload.reload()])
  }
  const choose = async (input: HTMLInputElement) => {
    const file = input.files?.[0]
    input.value = ''
    if (!file) return
    const done = await save(async () => putUpload(project, await png128(file)), 'The image is saved')
    if (done) await setLook({ icon: 'upload' })
    await changed()
  }
  const remove = async () => {
    if (!(await save(() => removeUpload(project), 'The image is removed'))) return
    if (local.icon === 'upload') await setLook({ icon: 'auto' })
    await changed()
  }
  const current = local.icon || 'auto'
  return (
    <div class="fm">
      <div class="fr">
        <div class="grow">Preview</div>
        <span class="pset-preview">
          {look?.mark === 'emoji' && look.emoji ? (
            <span class="pj" style={{ '--h': hue }}>
              {look.emoji}
            </span>
          ) : (
            <ProjectMark name={name} hue={hue} image={look?.image} />
          )}
        </span>
      </div>
      <SelectRow
        label="Icon source"
        help={`Auto takes the first source that it finds: your image, the ${tracker} logo, a repository logo, an organization avatar, then the letter.`}
        value={current}
        options={iconChoices(local.github ?? [], {
          upload: upload.data.value ?? false,
          tracker: settings?.logo ? tracker : undefined,
          current,
        })}
        onChange={(icon) => void setLook({ icon })}
      />
      <SettingRow label="Your image" help="PNG, JPEG or SVG. OverSire scales it to 128 px.">
        {(control) => (
          <div class="f pset-wrap">
            <input
              {...control}
              type="file"
              accept="image/png,image/jpeg,image/svg+xml"
              onChange={(e) => void choose(e.currentTarget)}
            />
            <CanWrite>
              {upload.data.value && (
                <Button small kind="risk" onClick={() => void remove()}>
                  Remove
                </Button>
              )}
            </CanWrite>
          </div>
        )}
      </SettingRow>
      <SettingRow label="Color" help="For the letter icon and the project chips.">
        {(control) => (
          <fieldset
            class="pset-colors"
            disabled={control.disabled}
            aria-describedby={control['aria-describedby']}
          >
            <legend class="sr">Color</legend>
            {[['', 'No color'] as const, ...COLORS].map(([hex, color]) => (
              <label key={hex} title={color} style={hex ? { '--h': hex } : undefined}>
                <input
                  type="radio"
                  name="pset-color"
                  class="sr"
                  checked={(local.color ?? '').toUpperCase() === hex}
                  onChange={() => void setLook({ color: hex || 'none' })}
                />
                <span aria-hidden="true">{hex ? '✓' : 'None'}</span>
                <span class="sr">{color}</span>
              </label>
            ))}
          </fieldset>
        )}
      </SettingRow>
      <SwitchRow
        label="Show in sidebar"
        checked={!look?.hidden}
        onChange={(on) => void setLook({ hidden: !on })}
      />
    </div>
  )
}
