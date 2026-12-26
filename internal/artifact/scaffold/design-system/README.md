# [TITLE]

This design system sets the look of the pages that use it. `tokens.json` holds the tokens in the design-tokens
format. `tokens.css` holds the same tokens as `--ds-*` custom properties. `index.html` shows them.

Replace each bracket in this file with the rules of the product. Keep the sections.

## Voice

[HOW THE PRODUCT SPEAKS: the person, the tense, the length of a sentence and the words to avoid.]

## Type

- Body: Inter, `--ds-font-body`. Headings: Space Grotesk, `--ds-font-head`.
- The scale is `--ds-step--1` to `--ds-step-5`. Use no other size.
- [THE RULES OF THE TEXT: the weight of a heading, the length of a line, the case of a label.]

## Color

- Ground, ink, muted and line: `--ds-ground`, `--ds-ink`, `--ds-muted`, `--ds-line`.
- At most two accents: `--ds-accent`, `--ds-accent-2`. Tell two colors apart by lightness too.
- Status: `--ds-ok`, `--ds-warn`, `--ds-bad`. Color is never the only signal.
- The contrast of text on its background is at least 4.5:1, or 3:1 for text of 24 px and more.

## Space

- `--ds-space-1` to `--ds-space-8` are 4, 8, 12, 16, 24, 32, 48 and 64 px. Use them for each gap, margin and padding.
- The radius is `--ds-radius`.

## Components

- Button: [THE RULES OF A BUTTON: the height, the padding, the states.]
- Input: [THE RULES OF AN INPUT: the label, the border, the focus ring.]
- Card: [THE RULES OF A CARD: the panel, the border, the padding.]

## Do

- [A RULE TO FOLLOW.]

## Do not

- [A RULE TO BREAK NEVER.]
