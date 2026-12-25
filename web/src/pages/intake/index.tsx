import './intake.css'
import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { intakeBadge } from './data'
import { Enhance } from './Enhance'
import { Groom } from './Groom'
import { Intake } from './Intake'

export const area: PageArea = {
  routes: [
    { path: 'intake', view: Intake, nav: 'intake' },
    { path: 'intake/:project/:id', view: Intake, nav: 'intake' },
    { path: 'intake/enhance/:key', view: Enhance, nav: 'intake' },
    { path: 'groom', view: Groom, nav: 'intake' },
  ],
  nav: [
    {
      id: 'intake',
      to: 'intake',
      label: 'Intake',
      icon: 'intake',
      section: 'main',
      order: 30,
      badge: intakeBadge,
    },
  ],
  commands: [
    { id: 'intake.go', title: 'Go to Intake', icon: 'intake', keys: 'g i', run: () => navigate('intake') },
  ],
}
