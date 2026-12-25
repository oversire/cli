// Draws the mermaid boxes of a Markdown view. The colors come from the tokens of the view.

type Mermaid = {
  initialize(config: object): void
  render(id: string, source: string): Promise<{ svg: string }>
}

// mermaid has one config for the page. One view draws at a time.
let queue = Promise.resolve()
let seq = 0

function config(at: HTMLElement): object {
  const probe = document.createElement('i')
  at.append(probe)
  const color = (name: string) => {
    probe.style.color = `var(--${name})`
    return getComputedStyle(probe).color
  }
  probe.style.fontFamily = 'var(--sans)'
  const font = getComputedStyle(probe).fontFamily
  const [panel, soft, ink, mute, edge, line, sel] = [
    color('panel'),
    color('soft'),
    color('ink'),
    color('mute'),
    color('edge'),
    color('line'),
    color('sel'),
  ]
  probe.remove()
  const [r = 0, g = 0, b = 0] = panel.match(/\d+/g)?.map(Number) ?? []
  return {
    startOnLoad: false,
    securityLevel: 'strict',
    theme: 'base',
    fontFamily: font,
    themeVariables: {
      darkMode: r + g + b < 384,
      fontFamily: font,
      fontSize: '12.5px',
      background: panel,
      primaryColor: soft,
      primaryBorderColor: edge,
      primaryTextColor: ink,
      secondaryColor: soft,
      tertiaryColor: soft,
      lineColor: mute,
      textColor: ink,
      edgeLabelBackground: panel,
      clusterBkg: soft,
      clusterBorder: line,
      noteBkgColor: sel,
      noteTextColor: ink,
    },
  }
}

// The source with the number of each line, and the bad line marked.
function showError(box: Element, source: string, err: unknown): void {
  const bad = Number(/line (\d+)/i.exec(err instanceof Error ? err.message : String(err))?.[1] ?? 0)
  const note = document.createElement('p')
  note.className = 'mm-err'
  note.textContent = `The diagram has an error${bad ? ` on line ${bad}` : ''}. The source shows instead.`
  const code = document.createElement('pre')
  source
    .replace(/\n$/, '')
    .split('\n')
    .forEach((text, i) => {
      const row = document.createElement('span')
      row.className = i + 1 === bad ? 'mm-ln mm-bad' : 'mm-ln'
      row.textContent = `${i + 1}  ${text}`
      code.append(row)
    })
  box.querySelector('.mm-body')?.replaceChildren(note, code)
}

async function draw(mermaid: Mermaid, box: Element, at: HTMLElement): Promise<void> {
  if (!box.isConnected) return
  const source = box.querySelector('.mm-src')?.textContent ?? ''
  const id = `mmd${++seq}`
  mermaid.initialize(config(at))
  try {
    const { svg } = await mermaid.render(id, source)
    const body = box.querySelector('.mm-body')
    if (body) body.innerHTML = svg
    const large = box.querySelector<HTMLButtonElement>('.mm-x')
    if (large) large.disabled = false
  } catch (err) {
    document.getElementById(`d${id}`)?.remove() // mermaid leaves its work element
    showError(box, source, err)
  }
}

export function drawDiagrams(mermaid: Mermaid, at: HTMLElement): void {
  for (const box of at.querySelectorAll('.mm')) queue = queue.then(() => draw(mermaid, box, at))
}
