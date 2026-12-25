import './conduct.css'
import type { PageArea, RouteProps } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { RunPage } from './run'
import { StartPage } from './start'

function Conduct({ params, query }: RouteProps) {
  const id = params.id ?? ''
  // A run id starts with r-, so "new" is the dialog.
  return id === 'new' ? <StartPage query={query} /> : <RunPage key={id} id={id} />
}

export const area: PageArea = {
  routes: [{ path: 'run/conduct/:id', view: Conduct, nav: 'runs' }],
  commands: [
    {
      id: 'conduct.new',
      title: 'Start a conductor run',
      icon: 'runs',
      run: () => navigate('run/conduct/new'),
    },
  ],
}
