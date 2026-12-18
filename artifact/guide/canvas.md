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
