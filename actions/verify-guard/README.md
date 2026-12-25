# OverSire verify guard

A composite action for GitHub Actions. It tells if the test steps of a job can skip, because a full local pass of OverSire Verify, or an earlier CI pass, covers the tree of the commit.

The OverSire daemon of the machine that pushed posts the commit status `oversire/verify/<job>` through the `gh` login of the user. The guard accepts that status only from the logins that you allow. The guard never fails the job: it always exits 0.

## Use

Put the guard first in each job that Verify covers. Put `if: steps.guard.outputs.covered != 'true'` on each test step. Signing, notarization and deploy steps never take the `if`: they always run.

```yaml
permissions:
  contents: read
  statuses: read
  actions: read
  checks: read

jobs:
  test:
    runs-on: macos-latest
    steps:
      - uses: actions/checkout@v4
      - id: guard
        uses: oversire/cli/actions/verify-guard@<tag>
        with:
          job: test
          logins: ${{ vars.OVERSIRE_VERIFY_LOGINS }}
      - if: steps.guard.outputs.covered != 'true'
        run: go test ./...
      - name: Sign            # no if: it always runs
        run: ./sign.sh
```

Set the repo variable `OVERSIRE_VERIFY_LOGINS` to the GitHub logins whose statuses count, for example `alice,bob`.

In OverSire, add a cover entry for each job: `oversire verify repo --cover test="go test ./..."`, or the Tests section of the project settings in the web UI. For a matrix, give each case its own job name, for example `job: test-${{ matrix.os }}`, and add a cover entry for each name.

## Inputs

| Input | Default | Meaning |
|---|---|---|
| `job` | (required) | The job name in `oversire/verify/<job>`. |
| `logins` | empty | Comma-separated GitHub logins whose statuses count. Empty: the guard never covers. |
| `timeout` | `60` | Seconds to wait for the status. |
| `sha` | the PR head, else `github.sha` | The commit. |
| `token` | `github.token` | A token that can read statuses, actions and checks. |

## Outputs

| Output | Meaning |
|---|---|
| `covered` | `true` when the test steps can skip. |
| `reason` | Why: `local pass: <text>`, `CI pass in run <id>`, `no pass for this tree`, `no allowed logins`, `the PR is behind its base` or `API error: <text>`. |

## How it decides

1. With no `logins`, the job is not covered.
2. On `pull_request`, the PR must not be behind its base. Else a status on the head can cover a merge result that nobody tested.
3. A `success` status `oversire/verify/<job>` from an allowed login covers the job.
4. An earlier successful run of the same workflow in the last 14 days, on the same tree, covers the job when its job of the same name passed and the guard did not skip it. The guard marks each job that it covers with the annotation `OverSire verify guard`, so a skipped job never counts as a CI pass.
5. Else the guard reads the statuses again each 5 s until `timeout`.

An API error gives `covered=false` with the error in `reason`. The guard writes one line to the job summary. It needs `gh` and `jq`, which the GitHub-hosted runners have.
