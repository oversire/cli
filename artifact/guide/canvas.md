# Canvas

A canvas is a set of HTML boards on one surface, with notes between them. The starter of
`oversire artifact new --kind canvas` holds `trebi.json`, `canvas.json` and `house.css`.

## The shape of canvas.json

```json
{
  "v": 3,
  "title": "Checkout",
  "boards": {
    "cart.html": { "x": 0, "y": 0, "w": 390, "h": 844, "title": "Cart" }
  },
  "order": ["cart.html"],
  "notes": {
    "row-1": { "x": 0, "y": -72, "text": "Phone", "kind": "title1" }
  }
}
```

- `v` is 3.
- `title` is the title of the canvas.
- `boards` maps each board file to its frame: `x`, `y`, `w` and `h` in px, and its `title`.
- `order` lists each board file in the order of the reading. A board that is not in `order` goes at the end.
- `notes` maps each note id to its `x`, `y`, `text` and `kind`. The kind `title1` is the title of a row. The kind `note`, or no
  kind, is a plain note. `maxW` caps the width of the text.

## Write a board

- Write the board entry in `canvas.json` first. Then write the board file. Use one file for each write.
- Each board file links `house.css` at the root of the bundle: `<link rel="stylesheet" href="house.css">`.
- Leave 80 px between two frames in a row. Leave 120 px between two rows.
- Use one `title1` note for each row.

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
