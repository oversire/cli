import { describe, expect, it } from 'vitest'
import source from '../vendor/markdown-it.min.js?raw'
import { type Libs, markdownRenderer } from './markdownRenderer'

// The vendored file sets the global, as it does in the page.
new Function(source)()
const md = markdownRenderer(globalThis as unknown as Libs, 'here:7690')

describe('markdown', () => {
  it.each<[string, string, string[], string[]]>([
    ['escapes raw HTML', '<img src=x onerror=a()> <b>no</b>', ['&lt;img', '&lt;b&gt;'], ['<img', '<b>']],
    [
      'shows a remote picture as a link',
      '![a cat](https://x.test/c.png)',
      ['<a class="pic"', 'href="https://x.test/c.png"', '>a cat</a>'],
      ['<img'],
    ],
    [
      'puts no link in a link',
      '[![badge](https://x.test/b.svg)](https://x.test)',
      ['<span class="pic"'],
      ['<img', '<a class="pic"'],
    ],
    ['opens another host in a new tab', 'https://x.test/a', ['target="_blank"', 'rel="noopener"'], []],
    [
      'keeps a link to this host in the tab',
      '[a](http://here:7690/ui/work)',
      ['href="http://here:7690/ui/work"'],
      ['target='],
    ],
    ['makes no link of a file name', 'see README.md and run.sh', ['README.md and run.sh'], ['href']],
    ['makes no script link', '[a](javascript:alert(1))', ['[a]'], ['href']],
    [
      'makes a diagram box, with the source escaped',
      '```mermaid\nflowchart LR\n  a["<i>"] --> b\n```',
      ['class="mm"', '&lt;i&gt;'],
      ['<i>'],
    ],
  ])('%s', (_, text, has, hasNot) => {
    const html = md.render(text)
    for (const part of has) expect(html).toContain(part)
    for (const part of hasNot) expect(html).not.toContain(part)
  })

  it('folds "Technical plan" up to the next h2, with its counts', () => {
    const html = md.render(
      '## Overview\n\nA\n\n## Technical plan\n\n### Changes\n\n- one\n  - nested\n- two\n\n### Tests\n\n1. one\n\n## Original request\n\nB',
    )
    const [before = '', rest = ''] = html.split('<details class="plan"><summary>')
    const [plan = '', after = ''] = rest.split('</div></details>')
    expect(before).toContain('Overview')
    expect(plan).toContain(
      '<h2>Technical plan</h2>\n<span class="plan-count">2 changes · 1 test</span></summary><div>',
    )
    expect(plan).toContain('nested')
    expect(after).toContain('Original request')
  })

  it('folds nothing without that heading', () => {
    expect(md.render('## Plan\n\nA')).not.toContain('<details')
  })
})
