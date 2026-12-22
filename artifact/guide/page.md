# Page

A page is one HTML file that links `house.css`. The starter of `oversire artifact new --kind page` holds `index.html` and
`house.css`.

- Keep `index.html` at the root of the draft. It is the entry.
- Link the house style in the head: `<link rel="stylesheet" href="house.css">`.
- Put the title in `<title>` and in one `<h1>`.
- Start with the `[YOUR HEADLINE]` section. Replace the bracket with the real text, then add the sections that the subject needs.
- Set `data-oid` on each element that a person can point at: sections, tables and figures. Use a short name that stays the same in each
  version, for example `data-oid="headline"`. Then a comment follows the element to the next version, also after a redesign. Use each
  name one time in a page.
- Use the tokens of `house.css` for each color, font, size and gap. See `oversire artifact guide design`.
- A page is for a report, a plan or a comparison. Do not use a page for a UI preview: use a canvas. See `oversire artifact guide canvas`.
- Run `oversire artifact put <id>` to make the page a version. The check gives Tier A to a page with no script.

## The features of This Mac

A page that keeps data, shows an upload, saves a file or asks who reads it needs the bridge of the host. Add `trebi.json`
to the draft and declare each feature that the page uses under `capabilities`:

```json
{"type": "app", "entry": "index.html", "capabilities": {"db": {"collections": {"tasks": {"scope": "shared"}}}, "assets": {}, "user": {}}}
```

- `db` keeps the documents of the artifact in collections. `db.get`, `db.put`, `db.list` and `db.delete` run through
  `trebi.js`. A `shared` collection has one set of documents. A `viewer` collection keeps one set for each reader: the
  owner, or each share link. Declare each collection in `trebi.json`; another name gives `not_declared`. A document is at
  most 64 KiB, and an artifact holds at most 10,000 documents. The draft and each version of an artifact share the data.
- `assets` keeps an upload with the artifact. `assets.put` gives the path of the file (`assets/<sha8>-<name>.<ext>`), and
  `assets.list` gives the uploads. Show an upload by its path, as any file of the page. The type is png, jpeg, gif, webp,
  svg or pdf.
- `downloads` lets `downloads.save` ask the person where to save a file.
- `comments` gives the comments of a saved version, and `user` gives `user.get`: the name and the role of the reader.
- `ask` and `connectors` are off on This Mac. A page that declares them fits in part, and the call gives `unavailable`.

A page with `trebi.json` is Tier C. It fits This Mac when it declares only the features above. `oversire artifact put <id>`
answers with the fit of the page.
