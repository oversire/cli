# Canvas

A canvas is a set of HTML boards on one surface, with notes between them. Use a canvas for each UI preview: a screen, a dialog, a panel or a flow of an app. The starter of `oversire artifact new --kind canvas` holds `trebi.json`, `canvas.json` and `house.css`.

## The shape of canvas.json

```json
{
  "v": 3,
  "title": "Checkout",
  "boards": {
    "cart.html": { "x": 0, "y": 0, "w": 390, "h": 844, "title": "Cart", "is_interactive": true },
    "cart-empty.html": { "x": 470, "y": 0, "w": 390, "h": 844, "title": "Cart, empty" }
  },
  "order": ["cart.html", "cart-empty.html"],
  "notes": {
    "row-1": { "x": 0, "y": -56, "text": "Phone", "kind": "title1", "size": 28 },
    "why-1": { "x": 0, "y": 864, "text": "The total changes when the person changes a quantity.", "maxW": 390, "size": 14 }
  }
}
```

- `v` is 3.
- `title` is the title of the canvas.
- `boards` maps each board file to its frame: `x`, `y`, `w` and `h` in px, its `title`, and `is_interactive`.
- `is_interactive` is `true` when the controls of the board work. The viewer shows the tag "Interactive" and a Play button on that board. The person opens the board in Play to use the controls. A board with no `is_interactive` is static. Do not set `is_interactive` on a static board.
- `order` lists each board file in the order of the reading. A board that is not in `order` goes at the end.
- `notes` maps each note id to its `x`, `y`, `text` and `kind`. The kind `title1` is the title of a row. The kind `note`, or no
  kind, is a plain note. `maxW` caps the width of the text.
- `size` is the font size of a note, in px of the canvas. The text zooms with the boards. Set `size` on each note.
  With no `size`, the viewer uses 120 px for a `title1` and 40 px for a note. These sizes are for a canvas of
  claude.ai. Next to boards at the real size of a UI, they are too large and go into the boards.
- Use `"size": 28` for a `title1` and `"size": 14` for a note. Use `"size": 16` for an intro text above the first row.

## A UI preview

- Make one board for each screen, each state and each variant. For example, when a select changes a dialog, make one board for each option.
- Give each board the real size of the UI. A window is 1280 by 800 px. A dialog has its real size, for example 560 by 640 px. A phone screen is 390 by 844 px.
- Make the content fit the board. The board does not scroll, unless the real UI scrolls. A board with controls that work is as high as its highest state.
- A control changes only its board. The other boards and the notes do not move.
- To show controls that work, add one board with the controls and set `"is_interactive": true` on it. Keep a static board for each state.
- Put each explanation in a note next to its board, not in the board. Use `maxW` to keep the note narrow.
- Put the boards of a flow in one row, in the order of the flow.

## Write a board

- Write the board entry in `canvas.json` first. Then write the board file. Use one file for each write.
- Each board file links `house.css` at the root of the bundle: `<link rel="stylesheet" href="house.css">`.
- Leave 80 px between two frames in a row.
- Put a note 20 px below its board. A line of a note at `"size": 14` is about 18 px high. At `"maxW": 390`, a line holds
  about 55 letters.
- Leave 120 px between the last line of the notes of a row and the next row.
- Use one `title1` note for each row. Put it 56 px above the top of its row, so that a line at `"size": 28` ends
  before the boards.
- Set `data-oid` on each element that a person can point at: buttons, inputs, cards, titles and images. Use a short name that
  stays the same in each version, for example `data-oid="cta"`. Then a comment follows the element to the next version, also
  after a redesign. Use each name one time in a board.

Example of a board file:

```html
<!doctype html>
<html lang="en">
<head><link rel="stylesheet" href="house.css"></head>
<body>
	<h1 data-oid="headline">Cart</h1>
	<label>Quantity <input data-oid="qty" type="number" value="1"></label>
	<button data-oid="cta">Checkout</button>
</body>
</html>
```

## Limits

- 200 boards at most.
- 500 notes at most.
- The side of a board is 20000 px at most.

## Save

- Run `oversire artifact put <id>` to make the canvas a version. The check gives Tier B to a canvas.

## A canvas pulled from claude.ai

`oversire artifact pull <claude.ai link>` imports a canvas of claude.ai as a canvas of This Mac. The daemon moves the
files out of the `project/` folder of the canvas, drops `support.js` (the runtime of claude.ai) and writes `trebi.json`.

- The boards keep the `.dc.html` format. The host adds its own reader, so the template, the holes, the conditions and
  loops, the child boards and the logic class run as on claude.ai.
- Each upload of the canvas is a file under `assets/`. The daemon points each `/_blob/<id>` of `canvas.json`, of the
  boards and of the styles to that file. A reference with no saved upload stays as it was, and the daemon logs it.
- The keys of the canvas are read as they are: `pages`, `expand: fill`, `radius` and the note kinds of its editor.
  The hints of the editor (`<x-dc>`) are ignored.
- A pulled canvas runs on This Mac only. A move to a Claude account is refused: its format changed.
