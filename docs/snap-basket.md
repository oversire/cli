# Snap Basket

Snap Basket puts screenshots with marks and notes into one intake ticket. An agent can then read the ticket and the images, and find the cause in the code.

To start an agent with a prompt and a few files in one step, use [New session](new-session.md).

## Flow

1. Press ⌃⌥⌘S in any app on a Mac with the shim. The overlay opens on each display.
2. Click a window, or drag an area. Space switches between the window mode and the area mode. Esc cancels.
3. The shim sends the shot to the home. The web page of the basket (`/ui/snap/<id>`) opens. **Add a picture** on the page, or `oversire snap add FILE`, adds an image from a machine with no shim.
4. Add boxes, a crop and notes. **Move earlier** and **Move later** set the order.
5. Send the basket.

| Button | Result |
|---|---|
| **Make a ticket** | One intake item with the images. |
| **Send to an agent** | One intake item with the images. Then a session starts in the main checkout of the project, with the snap prompt. The agent writes the title and the description. |
| **Add to the item** | The images and the text go to the item of the key. |
| **Send to the session** | The basket goes to a live session of the home. |
| **Copy the text**, **Download the pictures** | The text and the image files, for a different tool. |

The project comes from the window title, else from the last project. When a screenshot names a different project, the page shows a warning.

The command is `oversire snap` (`add`, `ls`, `show`, `export`, `set`, `rm`, `send`).

## Keys

Global, in the shim (change them in the settings of the shim):

| Key | Action |
|---|---|
| ⌃⌥⌘S | Take a snap |
| ⌃⌥⌘B | Show the snap basket (`/ui/snap`) |

On the page of a basket, press ? for the list. Z undoes, ⇧Z redoes, B draws a box, C crops.

## Files

The home daemon keeps the baskets. `<data>/core.db` has one document of the kind `flow.snaps` for each basket, with the basket id: project, state, shot order, marks, notes, the item after the send. The pictures are files:

```text
<data>/snaps/<basket-id>/
  <shot-id>.png         the full capture
  send/                 the rendered files of the last send
    snap-N.png          the crop with the numbered marks
    snap-N-clean.png    the crop with no marks
    snap-N-mark-M.png   a zoom of a small mark
```

The first start copies each old `<data>/snaps/<basket-id>/basket.json` one time. The daemon does not read them again (see "Old data files" in the README). A basket with no folder does not show.

Sent baskets stay for the **Keep sent baskets** time (`/ui/settings/general`, 30 days by default). Then the daemon deletes them.

A shot that the shim cannot send stays in `~/Library/Application Support/OverSire/unsent` until the home has it.

## The ticket

The title is `Snap basket · N shots · <first note>`. The description has one section for each shot: the file names, the size, the app and window title, the note, and each mark as a pixel box from the top-left corner of `snap-N.png`.

## The snap prompt

Change the prompt on `/ui/settings/agents`, **Snap basket prompt**. The placeholders:

| Placeholder | Value |
|---|---|
| `{key}` | the ticket key, for example `SLING-412` |
| `{item}` | the work item id |
| `{intake}` | the intake id |
| `{count}` | the shot count |
| `{workspace}` | the Plane workspace |
| `{project}` | the project key |
| `{dir}` | the download folder for the images |

The session uses the agent of the project. The project needs a folder in its settings.

## Failures

- A failed upload gets more tries. If files still fail, the basket shows as partial. Click **Retry** on `/ui/snap`.
- The home keeps the item of a send before it uploads a picture. If a send stops there, the basket shows as partial, and **Retry** uses the same item. **Retry** starts no agent session.

## Privacy

- Shots and notes stay on your machines until you send a basket. OverSire sends them only to your tracker.
- OverSire sends no telemetry.

## Permissions

The shim needs the Screen Recording permission. On the first snap with no permission, the shim shows **Turn on Screen Recording**. Turn it on for OverSire in System Settings, then open OverSire again. macOS applies the permission only after a restart.
