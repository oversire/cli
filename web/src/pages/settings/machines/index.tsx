import { session } from '../../../api/session'
import type { Parts } from '../frame/pages'
import { Browsers } from './Browsers'
import { Devices, JoinRequests, MachineList, RunSessionsOn } from './Machines'
import { Runbooks } from './Runbooks'
import { Hooks, Terminals, Tests } from './ThisMachine'
import './page.css'

function Machines() {
  return (
    <>
      {session.value?.local && <JoinRequests />}
      <MachineList />
      <RunSessionsOn />
      <Devices />
      <Browsers />
      <Tests />
      <Hooks />
      <Terminals />
    </>
  )
}

export const machines: Parts<'machines' | 'runbooks'> = {
  machines: {
    rows: [
      'My machines',
      'Add a machine',
      'Run sessions on',
      'Apps and command lines',
      'Browsers',
      'HTTPS address',
      'Test slots',
      'Order of the machines',
      'Send runs to other machines',
      'Agent hooks',
      'Send tests to Verify',
      'Send CI polls to OverSire',
      'Live terminal',
    ],
    view: Machines,
  },
  runbooks: {
    rows: [
      'Runbooks',
      'Slots of a project',
      'Start rule of a queue',
      'Autopilot',
      'AI checks on quiet sessions',
      'Quiet after',
      'Add to the queue by label',
      'Remove finished worktrees automatically',
      'Feature areas',
    ],
    view: Runbooks,
  },
}
