# Add a provider

A provider is an adapter for one vendor in one layer of the daemon. A new vendor needs one package and one line in the registry.

| Layer | Interface | Fake | Suite |
|---|---|---|---|
| Tracker | `source.Tracker` | `adaptertest.NewFakeTracker` | `TrackerReads`, `Tracker` |
| Code host | `code.CodeHost` | `adaptertest.NewFakeCodeHost` | `CodeHost` |
| CI | `checks.CIProvider` | `checkstest.NewFakeCI` | `CI` |

The agent runtimes are not providers. See `adding-a-runtime.md`.

## 1. Rules

- An adapter is in `internal/adapter/<vendor>/`. It imports only `internal/core`, the modules and `internal/adapter`.
- An adapter does not import `os/exec`. All HTTP goes through `Env.HTTP`. All child processes go through `Env.Runner`.
- Only `cmd/oversire` and test files import an adapter. Only test files import `adaptertest`.
- A token never goes into a log, a fixture, a gate key or argv.
- A list or a map that the type calls "never nil" is `[]` or `{}` in JSON, not `null`.
- Events are hints. An event tells the daemon what to read again.

`TestImports` in `internal` checks the import rules.

The ticket store of the daemon is the built-in tracker (`internal/tracker/builtin`). It is a part of the `tracker` module, so it is not in `internal/adapter`. It has no account form and no token, it writes its own event rows, and it does not do the steps 7 and 8. Do not copy it for a vendor.

## 2. Make the package

Make the folder of section 1. The package has one exported `Descriptor(env)` and one type for the adapter. `env` is the `Env` of the package, as `github.Env`.

## 3. Fill in the descriptor

`vendors.Descriptor` tells what the vendor is and how to make the adapter.

- `ID` goes into the config and the event ids. Do not change it after a release.
- `Layer` is `LayerTracker`, `LayerCodeHost` or `LayerCI`.
- `Fields` are the inputs of the account form. The value of the first secret field is `Account.Token`.
- `Auth` is the list of the sign-in methods.
- `CLI` holds the data of the command line tool of the vendor. It is nil when the vendor has no tool.
- `Make` does no I/O. It gets the account only, and it keeps the `Env` of `Descriptor`.

A code host or CI adapter accepts `Values["repos"]` with one repo. `Poll` then covers only this repo. All instances of one login share its ETag cache and login name.

## 4. Implement the base interface

`vendors.Adapter` in `internal/vendors/adapter.go` is the base interface. `checks.NewRegistry` also checks the layer interface.

- `ID` is the descriptor id. It is equal to `Account().Provider`.
- `PollPolicy` gives the smallest poll interval and the requests for each hour.
- `Probe` reads the person of the token.
- `Poll` with an empty cursor sets a baseline. The cursor is the data of the adapter. Two polls never give the same event id.
- Set `Busy`, `RetryAfter` and `Budget` of the page from the answers of the vendor.

Map each failure to `vendors.Error`: use `StatusError`, `Transport`, `Decoding`, `Vendor` and `Unsupported`. A refused token is `ErrUnauthorized`.

## 5. Implement the layer interface

Implement `Tracker`, `CodeHost` or `CIProvider`. The comments on each method give the order and the limits of the result. A method with the comment "release 2" writes to the vendor.

## 6. Add the capabilities

An optional part is an interface. The type of the adapter gives the capability: add the methods, and `checks.Capabilities` shows it.

| Capability | Interface |
|---|---|
| `intake`, `intakeCreate` | `IntakeTriager`, `IntakeCreator` |
| `attachments`, `attachmentsRead`, `assets` | `AttachmentUploader`, `AttachmentReader`, `AssetResolver` |
| `timeline`, `labels`, `links`, `relations` | `TimelineReader`, `LabelManager`, `LinkManager`, `RelationManager` |
| `itemSearch`, `itemKeys` | `ItemSearcher`, `ItemKeyResolver` |
| `epics`, `epicHealth` | `EpicTracker`, `EpicUpdater` |
| `projectSettings`, `projectSettingsEdit` | `SettingsReader`, `SettingsEditor` |
| `webhooks`, `liveFeed` | `WebhookManager`, `LiveFeeder` |
| `deleteBranch`, `openChange`, `changeSearch` | `BranchDeleter`, `ChangeOpener`, `ChangeSearcher` |
| `collaborators`, `commitChecks`, `changeFiles` | `CollaboratorLister`, `CommitChecker`, `ChangeFilesReader` |
| `rerunJob`, `dispatch`, `gates`, `commitPolling`, `logs` | `JobRerunner`, `Dispatcher`, `GateApprover`, `CommitPoller`, `LogReader` |
| `block` | `BlockWriter`: one marked part at the end of the body of an item, for the write-back. The rest of the body stays byte for byte. |
| `attachmentRemove`, `fileOpen`, `bytes` | `AttachmentRemover`, `FileOpener`, `BytesKeeper` |
| `commentEdit`, `linkRemove`, `itemRemove` | `CommentEditor`, `LinkRemover`, `ItemRemover` (archive, delete, restore) |
| `relationList`, `details`, `batch` | `RelationLister`, `DetailLister`, `BatchWriter`: one call for many items |
| `projectCreate` | `ProjectMaker`: projects and statuses |
| `owners`, `repoWebhooks` | `OwnerLister`, `RepoWebhookManager` |

A file list can give `Attachment.URL`. Then no `AttachmentURL` call follows. An action whose capability is missing answers "<Vendor> has no X".

A capability with no interface is a flag: `priority`, `subItems`, `dates`, `estimate`, `changeActions`, `rerun`, `cancel` and `annotations`. Give the flags in `Flags`. Do not put a capability that has an interface in `Flags`. Without `changeActions`, `rerun` or `cancel`, `Perform` gives `Unsupported` of that capability.

## 7. Use the gate

The gate limits the calls of one login. A block of the vendor stops all of them.

```go
gate := env.Gates.Get(key, vendors.Limits{PerMinute: 60, Concurrent: 4, Reserved: 1})
```

- `key` names the login. It holds no token.
- For HTTP, copy `gatedHTTP` of `internal/adapter/plane`: each request enters the gate, and a 429 blocks it. For a `Runner`, call `gate.Enter` before the command and `gate.Block` for a limit.
- Give the quota of the answers to `gate.Record`.

## 8. Record fixtures

The tests do not call the vendor. They replay the answers in `testdata/` of the adapter. A test in `internal/` takes the replay, the answers and the suites from `internal/adapter/adaptertest`.

```go
r := adaptertest.NewReplay("testdata", http.DefaultClient, nil)
env := plane.Env{HTTP: r, Gates: vendors.NewGates(vendors.GatesOptions{}), Now: time.Now, Log: slog.Default()}
```

1. Record with a test account: `OVERSIRE_RECORD=1 go test ./<folder of the adapter>/`.
2. Read the new files. The recorder removes token values and JSON fields with a secret name. Make sure that no private data stays.
3. Run the test again without `OVERSIRE_RECORD`. A call with no fixture fails, and `Missing` gives its name.

- The name of a fixture comes from the method, the URL and the body, or from the command, its arguments and stdin.
- The nth equal call plays `<name>.<n>.json` when it is there, else the last one.
- The format is that of the old recorder of the app. A fixture from there with no body or stdin keeps its name. Its JSON keys of a body or of stdin are not sorted: rename such a copy to the name in `Missing`.
- For a refused token, use a second folder. The token is not in the name.

For a small test, `adaptertest.NewAnswers` gives answers that you write in the test.

## 9. Run the suites

A new adapter passes `adaptertest.Provider` and the suite of its layer. Each suite gives all problems in one error.

```go
err := adaptertest.Provider(ctx, func(s adaptertest.Scenario) (vendors.Adapter, error) {
	return newAdapter(s) // Unauthorized: a fixture with a 401 answer
})
err = adaptertest.Tracker(ctx, tracker)
```

- `TrackerReads` writes nothing. `Tracker` writes items into the first open project.
- `CodeHost` and `CI` take `ReadOnly` to skip the writes.
- The suites of `adaptertest` do not check `Flags`. A test of a code host or CI adapter asserts its flags.

The suites do not check the event rows, the labels, the links, the assets, the webhooks or the live feed. Test these in the adapter package.

## 10. Add the registry line

Add the descriptor to the `checks.NewRegistry` call in `cmd/oversire/providers.go`.

## Unsent changes

A change of an item or an epic of a linked tracker goes into a list in `core.db` (`tracker.unsent`) first. The command waits about 2 seconds for the tracker. Then it answers, and the daemon of the home sends the change later. These changes use the list: status, priority, labels, assignees, fields, comment, relations, a link, a file, the epic of an item, an epic and its update, and the triage of an intake item.

- These writes go direct: a new item, intake item, epic or label, and the delete of an intake item.
- "No answer" is `vendors.NoAnswer`: `ErrTransport`, `ErrRateLimited`, a time limit, or an error whose code is a status of 500 or more. Each other error is a refusal. Thus an adapter gives the status as the code of a 5xx answer.
- The changes of one item or epic go in order. A try with no answer waits 30 s, then double, at most 10 min.
- Before a change goes a second time, the daemon reads the tracker: the comments, the relations, the links, the files or the pending intake items. A field, the epic of an item and an epic change go again with no read.
- A file goes into the store of the home first. The list has only its hash. The clean of the store keeps the bytes while the list has the change.
- A refusal after the answer of the command writes the row `item.change_refused`. `item send KEY ID` tries it again. `item drop-change KEY ID` deletes it. For an epic, use `--epic EPIC` in place of the key. A refused triage does not stay: the item is in the intake again.
- The home does not move while changes wait. A restore of a backup deletes the list.
- An older daemon after a downgrade does not read the list. The changes stay in the file, and the next update sends them. They can then overwrite newer data at the tracker.
