# Design system

A design system is an artifact of the kind design-system. It holds three files at the root of its bundle: `README.md`,
`tokens.json` and `tokens.css`. The starter of `oversire artifact new --kind design-system` holds the three files and
`index.html`, a page that shows the tokens.

## Write one

- Write the rules of the product in `README.md`, in the sections Voice, Type, Color, Space, Components, Do and Do not.
  Replace each bracket. Keep the sections.
- `tokens.json` is a JSON object in the design-tokens format: one group for each type of token, and one object for each
  token with `$type` and `$value`. The file is 256 KiB at most.
- `tokens.css` holds the same tokens as `--ds-*` custom properties: `--ds-ground`, `--ds-ink`, `--ds-muted`,
  `--ds-line`, `--ds-accent`, `--ds-accent-2`, `--ds-ok`, `--ds-warn`, `--ds-bad`, the two fonts, the steps, the
  spaces and `--ds-radius`. Dark is the default. `:root[data-theme="light"]` and `prefers-color-scheme: light` set the
  light values.
- `index.html` is the preview: one swatch for each color and a type ramp. It links `tokens.css`.
- Save it with `oversire artifact put <id>`. The daemon checks the three files on each save: a missing file or a bad
  `tokens.json` refuses the save, and the daemon stores nothing.
- Make it the default with `oversire artifact system default <id|name>`. The system must have one saved version.

## Use one

- Install it into a draft: `oversire artifact system install <system> <id|name>`. The daemon copies the three files of
  the latest version into `ds/<name of the system>/` of the draft. A draft holds 8 systems at most.
- Read `ds/<name>/README.md` first. Follow its rules for the product.
- Link the tokens in the head of each page, after `house.css`:
  `<link rel="stylesheet" href="ds/<name>/tokens.css">`. The folder is at the root of the bundle.
- Use only the tokens of the system for the values that it covers: the `--ds-*` tokens. Keep `house.css` for the rest:
  the base type, the focus ring, the reduced motion and the `--t-*` tokens of the page library.
- A canvas gets an entry in `designSystems` of its `canvas.json`: `{id, name, version, folder}`. The daemon writes the
  entry on the install. Do not write it by hand.
