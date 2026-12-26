# Design

These rules give one look to each page of a session. Read this before the first page. Start with
`oversire artifact new --kind <page|canvas|doc>`: the daemon writes the starter files and `house.css`.

## Pick the kind

- A UI preview is a canvas: `--kind canvas`. A UI preview shows a screen, a dialog, a panel or a flow of an app. Read `oversire artifact guide canvas`.
- A report, a plan or a comparison is a page (`--kind page`) or a doc (`--kind doc`).
- Do not put a UI preview in a page. In a page, a control that changes the height of a mock-up moves the text below it.

## Text

- Write real text for the subject of the page. Use no filler text.
- When you do not know a value, write a gap in capital letters in brackets: `[YOUR PRICE]`, `[YOUR DATE]`, `[YOUR NAME]`.
  The user replaces each gap.
- Keep each sentence short. Use the active voice.

## Type

- Pick the type for the subject. The neutral pair is Inter for the body and Space Grotesk for the headings. `house.css` loads the two fonts.
- Use the scale `--os-step--1` to `--os-step-5`. Use no other size.
- Use `--os-space-1` to `--os-space-8` for each gap, margin and padding: 4, 8, 12, 16, 24, 32, 48 and 64 px.

## Color

- Use one ground color and zero to two accents. The accents have a near chroma and lightness: they have a near strength.
- Tell two colors apart by lightness too, not by hue only. A reader with a color vision deficiency must see the difference.
- The contrast of text on its background is at least 4.5:1. Text of 24 px and more can have 3:1.
- Use the tokens `--os-ground`, `--os-ink`, `--os-muted`, `--os-line`, `--os-accent`, `--os-accent-2`, `--os-ok`, `--os-warn` and
  `--os-bad`. They change with the theme. Use no fixed color. The `--t-*` tokens of the page library come from the same nine.

## Do not

- Use no gradient wash.
- Use no card with a colored left border.
- Use no emoji as an icon. Use an inline stroke SVG icon.

## Controls

- Use real `button`, `a` and `input` elements. A `div` with a click handler is not a control: the keyboard cannot reach it.
- Give a label to each input. A placeholder is not a label.
- Each touch target is at least 44 by 44 px.

## Motion and focus

- Respect the setting for reduced motion. `house.css` stops the transitions when the user asks for less motion. Add no transition
  that ignores the setting.
- Keep the focus ring of `house.css` visible. Do not set `outline: none`.

## Sizes

- A board of a canvas has the real size of the UI that it shows.
- A window is 1280 by 800 px.
- A dialog has its real size, for example 560 by 640 px.
- A phone screen is 390 by 844 px.
- A page root is fluid, 1280 to 1440 px wide.
