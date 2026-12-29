// The icons of the approved design, on a 16 px grid.
const ICONS = {
  clock: () => (
    <>
      <circle cx="8" cy="8" r="5.5" />
      <path d="M8 5v3.2l2 1.3" />
    </>
  ),
  up: () => <path d="m4.5 9.7 3.5-3.5 3.5 3.5" />,
  star: () => <path d="m8 2.5 1.7 3.5 3.8.5-2.8 2.7.7 3.8L8 11.2 4.6 13l.7-3.8L2.5 6.5 6.3 6z" />,
  camera: () => (
    <>
      <path d="M2.5 5.5h2.7L6.3 4h3.4l1.1 1.5h2.7v7h-11z" />
      <circle cx="8" cy="8.8" r="2" />
    </>
  ),
  home: () => <path d="M2.5 7 8 2.5 13.5 7v6a.5.5 0 0 1-.5.5H9.8V10H6.2v3.5H3a.5.5 0 0 1-.5-.5z" />,
  work: () => <path d="M2.5 4h1M2.5 8h1M2.5 12h1M6 4h7.5M6 8h7.5M6 12h7.5" />,
  intake: () => (
    <path d="M2.5 9.5 4.3 3.4a.6.6 0 0 1 .6-.4h6.2a.6.6 0 0 1 .6.4l1.8 6.1V12a1 1 0 0 1-1 1h-9a1 1 0 0 1-1-1zM2.5 9.5h3.2l.8 1.5h3l.8-1.5h3.2" />
  ),
  runs: () => (
    <>
      <circle cx="8" cy="8" r="5.5" />
      <path d="M6.7 5.8 10 8l-3.3 2.2z" />
    </>
  ),
  pr: () => (
    <>
      <circle cx="4.5" cy="4" r="1.5" />
      <circle cx="4.5" cy="12" r="1.5" />
      <circle cx="11.5" cy="12" r="1.5" />
      <path d="M4.5 5.5v5M11.5 10.5V6.5a2 2 0 0 0-2-2H7.8M9.3 2.8 7.6 4.5l1.7 1.7" />
    </>
  ),
  art: () => (
    <>
      <rect x="2.5" y="2.5" width="11" height="11" rx="2" />
      <path d="M2.5 6h11M6.5 6v7.5" />
    </>
  ),
  stats: () => <path d="M3 13V9M6.3 13V5M9.7 13V7.5M13 13V3" />,
  search: () => (
    <>
      <circle cx="7" cy="7" r="4.2" />
      <path d="m10.2 10.2 3.3 3.3" />
    </>
  ),
  gear: () => (
    <>
      <circle cx="8" cy="8" r="2" />
      <path d="M8 2v1.6M8 12.4V14M2 8h1.6M12.4 8H14M3.8 3.8l1.1 1.1M11.1 11.1l1.1 1.1M3.8 12.2l1.1-1.1M11.1 4.9l1.1-1.1" />
    </>
  ),
  plus: () => <path d="M8 3v10M3 8h10" />,
  more: () => <path d="M3.5 8h.01M8 8h.01M12.5 8h.01" stroke-width="2" />,
  down: () => <path d="m4.5 6.3 3.5 3.5 3.5-3.5" />,
  right: () => <path d="m6.3 4.5 3.5 3.5-3.5 3.5" />,
  x: () => <path d="m4 4 8 8M12 4l-8 8" />,
  link: () => (
    <path d="M6.8 9.2a2.5 2.5 0 0 0 3.6 0l2.2-2.2a2.5 2.5 0 0 0-3.6-3.6l-.8.8M9.2 6.8a2.5 2.5 0 0 0-3.6 0L3.4 9a2.5 2.5 0 0 0 3.6 3.6l.8-.8" />
  ),
  branch: () => (
    <>
      <circle cx="4.5" cy="3.8" r="1.5" />
      <circle cx="4.5" cy="12.2" r="1.5" />
      <circle cx="11.5" cy="5" r="1.5" />
      <path d="M4.5 5.3v5.4M11.5 6.5c0 2.4-3.4 2-6 3.4" />
    </>
  ),
  mac: () => (
    <>
      <rect x="2.5" y="3" width="11" height="7.5" rx="1.2" />
      <path d="M5.5 13h5M8 10.5V13" />
    </>
  ),
  eye: () => (
    <>
      <path d="M1.8 8S4 3.8 8 3.8 14.2 8 14.2 8 12 12.2 8 12.2 1.8 8 1.8 8z" />
      <circle cx="8" cy="8" r="1.8" />
    </>
  ),
  stop: () => <rect x="4" y="4" width="8" height="8" rx="1.5" />,
  term: () => <path d="m3 4.5 3.5 3.5L3 11.5M8.5 12h4.5" />,
  note: () => <path d="M3 3h10v7.5H8L5 13v-2.5H3z" />,
  merge: () => (
    <>
      <circle cx="4.5" cy="4" r="1.5" />
      <circle cx="4.5" cy="12" r="1.5" />
      <circle cx="11.5" cy="8" r="1.5" />
      <path d="M4.5 5.5v5M4.5 5.5C5 7.5 7.5 8 10 8" />
    </>
  ),
  bell: () => <path d="M4 11V7a4 4 0 0 1 8 0v4l1 1H3zM6.8 13.7h2.4" />,
  copy: () => (
    <>
      <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" />
      <path d="M10.5 5.5V4A1.5 1.5 0 0 0 9 2.5H4A1.5 1.5 0 0 0 2.5 4v5A1.5 1.5 0 0 0 4 10.5h1.5" />
    </>
  ),
  menu: () => <path d="M2.5 5h11M2.5 8h11M2.5 11h11" />,
  out: () => <path d="M9 3h4v4M13 3 7.5 8.5M11 9.5V13H3V5h3.5" />,
  max: () => <path d="M9.5 2.5h4v4M13.5 2.5 9 7M6.5 13.5h-4v-4M2.5 13.5 7 9" />,
  min: () => <path d="M13 7H9V3M9 7l4.5-4.5M3 9h4v4M7 9l-4.5 4.5" />,
  filter: () => <path d="M2.5 3.5h11L9.3 8.5v4l-2.6-1.3V8.5z" />,
  refresh: () => <path d="M13 8a5 5 0 1 1-1.6-3.7M13 2.5v2.8h-2.8" />,
  hide: () => (
    <>
      <path d="M2 8s2.2-4 6-4 6 4 6 4-2.2 4-6 4-6-4-6-4zM3 3l10 10" />
      <circle cx="8" cy="8" r="1.6" />
    </>
  ),
  failed: () => (
    <>
      <circle cx="8" cy="8" r="5.5" />
      <path d="m6.2 6.2 3.6 3.6M9.8 6.2 6.2 9.8" />
    </>
  ),
  unlinked: () => (
    <path d="M6.8 9.2a2.5 2.5 0 0 0 3.6 0l2.2-2.2a2.5 2.5 0 0 0-3.6-3.6M9.2 6.8a2.5 2.5 0 0 0-3.6 0L3.4 9A2.5 2.5 0 0 0 7 12.6M3 3l10 10" />
  ),
}

export type IconName = keyof typeof ICONS
export const ICON_NAMES = Object.keys(ICONS) as IconName[]

export function Icon({ name }: { name: IconName }) {
  const Shape = ICONS[name]
  return (
    <svg class="i" viewBox="0 0 16 16" aria-hidden="true">
      <Shape />
    </svg>
  )
}
