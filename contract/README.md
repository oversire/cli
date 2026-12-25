# OverSire wire contract

This folder owns the types that the daemon (Go), the app (Swift) and the cloud (TypeScript) share. Each side has its own types. `oversire/Contract/` and `cloud/src/contract/` hold byte copies of `schema/`, `fixtures/` and `prompts/`. Do not edit a copy.

## Files

- `schema/*.json`: JSON Schema, draft 2020-12.
  - `refs.json`: `ProviderID`, `AccountID`, `PersonRef`, the refs, `SubjectRef`.
  - `provider-event.json`: `ProviderEvent`, `EventSummary`.
  - `actions.json`: `ActionKind`, `ItemPatch`, `ChangeAction`, `RunAction`, `LaunchRequest`, `RelationKind`, `ItemRelation`, `RelationPatch`. Version 2: the relation kind `duplicate`.
  - `ai-task.json`: `AITask`, `AIInput`, `AIResult`, `AIUsage`.
  - `account.json`: `AccountConfig`.
  - `store.json`: the store records, `QueueLaneState` and `StoreOp`. Version 2.
  - `jobs.json`: `Job`, `JobTrigger`, `EventFilter`, `JobRun`. Swift names them `AIJob` and `AIJobRun`.
  - `suggestion.json`: `Suggestion`, `Proposal`.
  - `work-order.json`: `WorkOrder`, `WorkOrderDraft`, `SessionOrder`, `WorkOrderResult`.
  - `memory.json`: `MemoryEntry`, `MemoryDraft`, `ProjectMemory`.
  - `billing.json`: `UsageRow`, `LedgerEntry`, `BillingState`. Money is an integer in micro-USD.
  - `ai-endpoint.json`: `AIEndpoint`, `AIRoute`.
  - `groom.json`: `GroomResult`, `GroomProposal`, `GroomReview`. The result block of a Groom session, and the review record of a run. The daemon writes them and the app reads them.
  - `verify-run.json`: `VerifyRun`, `VerifyStall`, `VerifySpan`, `VerifyRequest`, `VerifyRunAnswer`, `VerifyRunsPage`, `VerifyLog`, `VerifyLoad`, `VerifyMachineSettings`, `VerifyPlace`, `VerifyPlacement`, `VerifyPlacementFrame`, `VerifyClaim`, `VerifyClaimAnswer`, `VerifyRemote`, `VerifyRepoSettings`, `VerifyJobCover`, `VerifyPushCheckAnswer`, `VerifyStatus`, `VerifyStatusesPage`, `VerifyFrame`, `VerifyMachines`, `VerifyMachine`, `VerifyAgain`. The Verify broker and the ledger on the group home.
  - `test-map.json`: `TestMap`, `TestMapSuite`, `TestMapUnit`, `TestMapRule`, `TestMapProposal`, `TestMapRevision`. The test map of a repo.
  - `verify-finding.json`: `VerifyFinding`, `VerifyEvidence`, `VerifyFindingPatch`, `VerifyFindingsPage`, `VerifyFindingFrame`. The findings of the Verify detectors.
  - `snap.json`: `SnapKind`, `SnapState`, `SnapTarget`, `SnapReason`, `SnapRect`, `SnapMark`, `SnapShot`, `SnapBasket`, `SnapList`, `SnapAdded`, `SnapShotEdit`, `SnapSet`, `SnapSend`, `SnapSendResult`. The screenshot baskets of the home daemon.
  - `alerts.json`: `AlertSettings`, `AlertSettingsPatch`, `NotifierKind`, `AlertChannel`, `AlertChannelAdd`, `AlertChannelTest`, `AlertTestResult`, `AlertsState`, `AlertHistoryPage`, `WaitReport`, `WaitReportAnswer`, `AlertOutcome`, `AlertsLink`, `DaemonAlerts`. Cloud alerts: the settings and the channels, the wait reports of the home daemon, and the history.
  - `agent-account.json`: `AgentAccountID`, `AgentLogin`, `AgentLimitLevel`, `AgentAccountSource`, `AgentAccountOrigin`, `AgentLimitWindowKey`, `WindowRef`, `AgentLimitWindow`, `AgentLimits`, `AgentAccountError`, `AgentAccount`, `AgentAccountAck`, `AgentAccountAckRequest`, `AgentAccountAckResult`, `AgentLimitLevels`, `AgentAccountsPage`, `AgentAccountReport`, and the views of the defined accounts (see `agents.json`). The plan limits of the agent accounts of the group. Not `account.json`. `AgentAccount.defined` links an observed account to a defined account.
  - `approvals.json`: `ApprovalRule`, `AskGroup`, `ApprovalSettings`, `ApprovalActivity`, `KeepGoingSwitch`. Auto-approve and Keep going. The plan of a question and the counts of a session are in `daemon.json` (`KeepGoingPlan`, `SessionAuto`).
  - `web.json`: `WebAccess`, `WebSession`, `WebPair`, `WebCode`, `WebDevice`, `WebDevicesPage`, `WebDeviceAccess`, `WebHttpsSet`, `WebHttps`. The paired browsers and HTTPS over Tailscale. No type holds a session token.
  - `agents.json`: `AgentView`, `AgentList`, `AgentTestRequest`, `AgentTestResult`. The agents with their derived command. The defined accounts are in `store.json` (`AgentAccountDef`, `AgentAccountDefID`, `AgentProvider`, `AgentAccountLogin`, `AgentMode`) and their views and routes in `agent-account.json` (`AgentAccountView`, `AgentEnvPreview`, `AgentAccountCheck`, `AgentAccountImportRequest`, `AgentAccountImportPlan`, `ImportScript`, `AgentAccountImportResult`).
  - `prices.json`: `RateCardView`, `AccountPeriod`, `CostExample`, `AccountPriceView`, `AgentPriceView`, `UnpricedModel`, `PricesPage`. The prices of the agent accounts, and the cost views of the home daemon. The records `RateCard`, `RateRow` and `AccountPricing` are in `store.json`. The cost object `UsageCost` is in `token-usage.json`.
  - `token-usage.json`: `TokenCounts`, `UsagePhase`, `TokenUsage`, `TokenUsageAppend`, `TokenUsageAppendResult`, `TokenUsageRowsPage`, `TokenUsageGroup`, `TokenUsageTotal`, `TokenUsagePage`, `CostKinds`, `UsageCost`. The token use of the agent sessions: one row for each model message, kept on the home daemon. Not `billing.json` (cloud AI credits).
  - `agent-span.json`: `AgentSpanKind`, `AgentSpanSub`, `AgentSpanSource`, `AgentSpanTie`, `AgentTimeSplit`, `AgentSpan`, `AgentSpanAppend`, `AgentSpanAppendResult`, `AgentSpanRowsPage`, `AgentSpanReport`, `AgentSpanPage`, `AgentWaitStats`, `AgentTimePhase`, `AgentTimeItem`, `AgentTimeAgent`, `AgentTimeSub`, `AgentTimeWaits`, `AgentAtWork`, `AgentTimeWall`, `AgentTimePage`. The time spans of the agent sessions: one row for each span, kept on the home daemon. The times have milliseconds.
  - `conduct.json`: `ConductRun`, `ConductScope`, `ConductGates`, `ConductConductor`, `ConductWorker`, `ConductReport`, `ConductGate`, `ConductMerge`, `ConductFinish`, `ConductLogLine`, and the states and kinds. A conductor run: many leaf tickets on one integration branch. The home daemon keeps the record (`/v1/runs`).
  - `vendor-data.json`: `VendorAccountState`, `VendorDataState`, `VendorMark`, `VendorRefresh`, `VendorRefreshAnswer`. The poll of the vendors on the home daemon: the state of the accounts, and the request for a read.
  - `logs.json`: `LogLine`, `LogsPage`, `LogsSettings`. The log of the daemon.
  - `problem.json`: `Problem`, `ProblemsPage`. What does not work now.
  - `project-look.json`: `ProjectLook`, `ProjectLooks`, `ProjectTrackerSettings`, `TrackerLogo`, `TrackerStatus`, `TrackerMember`. How a project shows, and its settings at the tracker.
  - `notice.json`: `Notice`, `NoticeButton`, `NoticeCall`, `NoticePress`, `ClientState`, `Handoff`, `NoticeSettings` and the frames. The notices of the home daemon for the shim and the pages.
  - `status-light.json`: `StatusLight`, `StatusLightFrame`. The light of the menu bar.
  - `popover.json`: `Popover`, `PopoverTab`, `PopoverSection`, `PopoverRow`, `PopoverBar`, `PopoverLink`. The rows of the menu bar popover.
  - `open-in.json`: `OpenInRequest`. A folder in the file manager or a terminal of the daemon machine.
- `fixtures/<type>/<case>.json`: sample values. The folder name is the type. `fixtures/mirror-read/<word>.json` has no schema: it is the answer of the daemon to one word of `mirror.read`, and the app decodes it.
- `prompts/<taskKind>.md`: the prompt of each AI task kind. `prompts/README.md` has the format.

## Change the contract

1. Edit `schema/`, `fixtures/` or `prompts/` here. Add a fixture for a new type. Update the Go types in `wire/`.
2. Copy the three folders to `oversire/Contract/` and `cloud/src/contract/`. Copy only into a worktree of your group, not through a link to a primary checkout.
3. In `oversire`, make only the changes of the table below. The app is frozen, and it permits only these two changes, in the same ticket as the contract change:

   | Contract change | What fails | What the freeze permits |
   | --- | --- | --- |
   | A new field in a fixture of a type that Swift has | `testFixturesRoundTrip`: Swift drops the field, so the JSON is different | Add the field to the Swift type and its coding. No UI and no logic that uses it. |
   | A new or changed prompt in `prompts/*.md` | `testPromptFilesAreInTheApp` | Run `scripts/gen-prompts.sh` and commit `PromptFiles.swift`. No hand edit. |

   Both change `Sources/`, so the next push of `oversire` makes a release.
4. In `cloud`, update `types.ts` and `decode.ts` when the cloud reads the type. A new fixture folder always needs a line in `TYPES` of `test/contract.test.ts`. A new schema file with a version above 1 needs a line in `VERSIONS` there. An extra event fixture `event/<kind>-<case>.json` needs a line in `special` there.
5. Run `scripts/contract-check.sh` here.

## Exception: cli-access.json

Until OVERSIRE-1185, the app writes `schema/cli-access.json`. It tells which app actions the command line can run.

1. Change `AppCalls` in `oversire`. The freeze rule applies.
2. Run `OVERSIRE_WRITE_CONTRACT=1 swift test --filter AppActionsParityTests` in `oversire`. It writes `oversire/Contract/schema/cli-access.json`.
3. Copy this one file to `cli/contract/schema/` and `cloud/src/contract/schema/`.
4. Add the command in `cli`. Run `scripts/contract-check.sh` in `cli`. It compares this file as all others.
5. Merge in the normal order, `cli` first.

## Tests

Each fixture must decode, encode again and give the same JSON (compare with sorted keys).
Go: `go test ./wire`. Swift: `swift test --filter ContractTests`. TypeScript: `npm test` in `cloud`.

## Version rule

Each schema file has `"x-oversire-schema"`. It is 1 for most files. `daemon.json` and `artifact.json` are 3. `actions.json`, `app-call.json`, `jobs.json`, `store.json` and `suggestion.json` are 2. The messages that cross the network
(`ProviderEvent`, `AITask`, `AIResult`) carry the same number in their `schema` field.

- A new optional field is compatible. Keep the number.
- A removed field, a renamed field, a new required field or a changed type is not compatible.
  Increase the number.
- The server must accept the last two numbers.
