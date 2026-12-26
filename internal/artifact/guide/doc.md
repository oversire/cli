# Doc

A doc is a Markdown file with blocks. The starter of `oversire artifact new --kind doc` holds `trebi.json` and `doc.md`.

## The manifest

`trebi.json` makes the bundle a doc:

```json
{ "type": "doc" }
```

Without `trebi.json`, the daemon checks the `.md` file as plain Markdown. The blocks of the library do not render then.

## The fences

- The entry is `doc.md`. It starts with one `# Title`.
- A block is a top-level fence with the name of an element and an id: three backticks, `t-<element>`, a space, `#<id>`.
- The body of a block is JSON. The element shows the data.
- A fence in a list or a quote stays plain code.
- Each id is unique. Use a to z, A to Z, 0 to 9, `_` and `-`.
- The elements are `t-chart`, `t-bars`, `t-kpi`, `t-table`, `t-card`, `t-form`, `t-ask`, `t-button`, `t-param`, `t-dataset` and `t-query`.

Example:

````markdown
```t-kpi #revenue
{ "text": "$1.2M" }
```
````

## Save

- Run `oversire artifact put <id>` to make the doc a version. The check gives Tier B to a doc.
