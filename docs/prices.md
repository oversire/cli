# Prices and cost

The home daemon calculates the estimated cost of the usage. The code is the package `cli/internal/usage/prices`. Only the home daemon calculates cost. The web UI and the CLI read it. A cost is never stored: the daemon calculates it again for each request. All money is in USD. Tokens stay raw.

The price is on the account, not on the agent. The record `agent-prices` of an account (id `<harness>:<id>`) has one of three kinds.

| Kind | The cost of the work |
|---|---|
| `subscription` | The fee, spread over the work of its period by list value. |
| `card` | Tokens times the price of the model on the rate card, less the card discount and the account discount. The two discounts multiply. |
| `none` | No cost. The tokens show as not priced. An account with no record is the same. The page shows the value of the tokens at the reference card of the provider (`referenceUsd`). |

## The login of the machine

A session with no defined account uses the login of the machine for its harness. Its usage rows have no account, or an observed account with no link. The prices count this usage as the login of the machine for the harness: the id `<harness>:login`, for example `claude:login`, and the label "Claude · Mac login". One row counts all the machines of the group.

- The name `login` is reserved. A defined account cannot have the id `<harness>:login`, so the two cannot clash.
- The page has one login row for each harness with such usage in the last 31 days, or with a login pricing of kind `subscription` or `card`. A row with no tokens in its period and no price is not on the page.
- The user prices the row like an account: on `/ui/settings/prices`, or with `oversire agent account price claude:login ...`. The record is in `agent-prices` with the id `claude:login`.
- The engine prices the usage with no defined account with this record, also in `GET /v1/usage?cost=1`. An agent with no account gets the price of the login row of its harness.
- The reference card of a row that is not priced: the built-in card for the provider `anthropic`, else the first card of the provider, else the built-in card. A login row of `codex` has the provider `openai`; another harness has `anthropic`.

## List price

`GET /v1/usage?cost=list` gives the price of the API, not your bill. It ignores the pricing of the accounts: each model has the list price, with no discount and no subscription spread. The card is the built-in card, or the first other card by id that has a row for the model. A model with no row is not priced. The commands have `--list` for it, and the epic page shows this cost.

## Rate cards

A rate card (collection `rate-cards`) has rows. A row has a model, a `validFrom` day and five prices in USD for each 1M tokens: input, output, write 5m, write 1h and cache read. Reasoning tokens are a part of output and have no price.

- Model match. A usage model takes the row with the same model id. Else it takes the row with the same `NormalModel`: lower case, with no `[..]` suffix, no vendor prefix (`anthropic/`), no Bedrock prefix or suffix and no date. A prefix does not match: `claude-opus-5` has no row of `claude-opus-5-5`.
- Rate lookup. The day of a token is its time bucket in the zone of home. The row with the latest `validFrom` on or before that day applies. Before the first `validFrom` of a model, its first row applies.
- Built-in card. The card `anthropic-api` is in the code. A store record with the same id replaces it. A delete of that record gives the built-in card back (a reset).

## Subscription spread

The factor of a period is `fee ÷ W`. `W` is the weighed value of all rows of the account in that period: all items and all machines, not only the rows of the query. The cost of a row is its weighed value times the factor. The cost is provisional until the period ends. `W = 0` gives factor 0.

The weighed value of a row is its list value at the weigh card (default `anthropic-api`). A model with no row on that card uses fixed kind weights. One unit is the input price of the base model row of the card (`anthropic-api`: `claude-sonnet-5-5`, $2).

| Kind | Weight |
|---|---|
| input | 1 |
| output | 5 |
| cache read | 0.1 |
| cache write 5m | 1.25 |
| cache write 1h | 2 |

Example: the account `claude:personal` costs $200 a month and renews on the 3rd. Its work from Dec 3 to Jan 3 is worth $6,610 at list price. The factor is 200 ÷ 6,610 = 0.030. An item with $6.59 at list price costs about $0.20.

A monthly period starts at 00:00 of the renew day in the zone of home. A renew day after the last day of a month uses the last day. A yearly period also has a renew month. The period of a `card` account is the calendar month.

## Rounding

The engine adds in `float64`. Each money value of an answer (`usd`, `listUsd`, each part of `byKind`) is rounded once to 6 decimals, half away from zero, after the sum of its group.

## Events

Each change of a card or a pricing writes `price.changed`. See `events.md`.
