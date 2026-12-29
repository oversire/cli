import { Button } from '../ui/Button'
import { Link } from '../ui/Link'
import { PageHead } from '../ui/PageHead'
import { paletteOpen } from './Palette'
import { type NavEntry, registry } from './registry'
import { ConnectionMark, FavMark, NavBadge, NavMark, useDaemon } from './Sidebar'

function Rows({ entries }: { entries: NavEntry[] }) {
  return (
    <div class="rows">
      {entries.map((e) => (
        <div key={e.id} class="row">
          <span class="m">
            <NavMark entry={e} />
          </span>
          <Link to={e.to} class="lk">
            {e.label}
          </Link>
          <span class="grow" />
          <FavMark entry={e} />
          <NavBadge entry={e} />
        </div>
      ))}
    </div>
  )
}

// The entries that the bar of the phone does not have.
export function More() {
  const nav = registry().nav.value
  const rest = nav.filter((e) => e.section !== 'projects' && !['home', 'work', 'runs'].includes(e.id))
  const projects = nav.filter((e) => e.section === 'projects')
  const newSession = registry().commands.find((c) => c.id === 'session.new')
  const daemon = useDaemon().data.value
  return (
    <div class="pg">
      <PageHead
        title="More"
        actions={
          <>
            {newSession && (
              <Button icon="plus" onClick={() => newSession.run()}>
                New session
              </Button>
            )}
            <Button
              icon="search"
              onClick={() => {
                paletteOpen.value = true
              }}
            >
              Search
            </Button>
          </>
        }
      />
      {rest.length > 0 && <Rows entries={rest} />}
      {projects.length > 0 && (
        <section>
          <div class="sec">
            <h2>Projects</h2>
          </div>
          <Rows entries={projects} />
        </section>
      )}
      <div class="f s m">
        <span class="cut">{daemon ? `${daemon.machine} · ${daemon.version}` : 'Daemon'}</span>
        <ConnectionMark />
      </div>
    </div>
  )
}
