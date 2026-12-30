# Drift CLI

`drift` is the command-line client for [Drift](https://ondrift.eu) — a simple, European serverless cloud. Everything you do on Drift happens through this one tool: create your environment, deploy serverless functions in six languages, host static sites, store data, and ship an entire application with a single command. There is no web dashboard and no browser step — running `drift` on its own opens a full-screen terminal dashboard (TUI) over your slices, functions, and data, and shaping a slice draws a form in the terminal too.

A **slice** is your isolated environment. It bundles three primitives:

- **Atomic** — serverless functions in Go, Python, Node.js, Ruby, PHP, and Rust.
- **Backbone** — your data and state: secrets, a NoSQL store, SQL databases, queues, blobs, a cache, locks, realtime channels, passwordless auth (KeyAuth), and a zero-knowledge vault.
- **Canvas** — static site hosting, served same-origin with your functions (no CORS).

## Install

```bash
go install github.com/ondrift/cloud/cli/cmd/drift@latest
```

This installs the `drift` binary into your `$GOBIN`. Or build from source:

```bash
git clone https://github.com/ondrift/cloud && cd cloud/cli
go build -o drift ./cmd/drift
```

## Getting started

```bash
drift account create                   # sign up (email verification)
drift file new                         # write a Driftfile: the slice, its shape, one function
drift atomic new hello -l go -m get    # write the source the function declares
drift plan                             # what applying it creates, and what it costs
drift apply                            # create the slice and deploy
```

The Driftfile is one HCL file declaring the whole slice: what runs on it and its
shape, every booking beside what it books. `drift file explain` describes every
block it can hold.

## Commands

### Dashboard

| Command | Description |
|---------|-------------|
| `drift` | With no arguments in a terminal, launches the full-screen interactive dashboard (a btop/k9s-style TUI) over your slices, functions, and Backbone data. In a pipe or CI (no TTY) it falls back to `--help`. |

### Account

| Command | Description |
|---------|-------------|
| `drift account create` | Sign up — username, email, password, email OTP verification. |
| `drift account login` | Authenticate; stores a session token in `~/.drift/session.json`. |
| `drift account logout` | End the current account's session on this machine: removes its tokens from `~/.drift/session.json` and leaves your other accounts and the device id alone. |
| `drift upgrade [version]` | Update the CLI via `go install` — latest by default, or pin a version (e.g. `drift upgrade v1.8.1`) to roll back. The dashboard nudges you when a newer release exists. |

### Slices

| Command | Description |
|---------|-------------|
| `drift file new` | Write a starter Driftfile, asking for the slice's name and the first function; `drift apply` then creates the slice. |
| `drift slice list` | List your slices; the active one is marked. |
| `drift slice use <name>` | Set the active slice for subsequent commands. |
| `drift slice resize [name]` | Reshape a slice on the same form, opened on what it already is (defaults to the active slice). Repricing and removal are confirmed on the form itself. |
| `drift slice restart` | Restart the active slice. |
| `drift slice delete <name>` | Delete a slice (double confirmation). |
| `drift slice domain verify\|remove\|list <host>` | Verify, list and remove custom domains. Domains are declared as `domain` blocks in the Driftfile's `edge` block. |
| `drift slice link list` | List the slices the active slice may call without leaving Drift (e.g. an app → your own observability slice). Links are declared as `links` in the Driftfile's `edge` block; use one from code with `drift.Edge.Slice("<slice>")`. |
| `drift slice snapshot create\|list\|download\|restore\|delete` | Portable backups — your data, with no Drift-specific files. |

### Atomic — serverless functions

| Command | Description |
|---------|-------------|
| `drift atomic new [name]` | Add a function to a backend &mdash; a flat file under `atomic/`, not a per-function folder. HTTP or queue trigger. Flags: `-l/--lang`, `-m/--method`, `-q/--queue`, `-a/--auth`, `-b/--backend`. |
| `drift atomic fetch [path]` | Resolve dependencies for every function found under a path. |
| `drift atomic run <dir>` | Run a function locally with hot reload. `--sql` adds the Driftfile's SQL databases. |
| `drift atomic list` | List deployed functions. A flow is listed as `flow` where code is listed by its language. |
| `drift atomic logs <name>` | View a function's logs (`logs purge` clears them). `--since 2h` (or `30m`, `7d`) keeps the lines of that window; it reaches at most the last 1000 lines of each function or worker, and no line older than the log retention. |
| `drift atomic metrics <name>` | Request count, error rate, average duration: totals since the slice last started, or with `--period 1h\|24h\|7d` those of that period. |
| `drift atomic redeploy\|rollback\|history <name>` | Manage deployed versions. |
| `drift atomic trigger\|alert\|egress\|auth <name>` | Configure triggers, alerts, outbound egress, and API-key auth. Egress is declared in the Driftfile's `edge.egress` block: no egress block leaves the slice open (the default), a block that names hosts without a mode is an allowlist of them, and a bare host admits every port on it. |
| `drift atomic trigger list\|run <name>` | `list` shows each schedule's last run (when, whether it worked, why not) and next run, in UTC; the last run is kept until the slice restarts. `run` starts a schedule now and returns once it has started. |
| `drift atomic backend list` | List your backends (single-language backends) and the functions each contains. |

A function or worker is removed by deleting its block from the Driftfile and running `drift apply`: the plan names the removal and the code, triggers and history that go with it.

A route starts with a fixed word: `POST /orders/:id` is a route, `POST /:id` is refused.

A Node backend with no `package.json`, or one whose only dependency is `@ondrift/sdk`, is given the SDK by the CLI. A `package.json` with other dependencies must list `@ondrift/sdk` beside them, or the deployed function cannot load it. Each build prints which SDK it shipped.

### Flow: functions built from steps

A flow is a function with no code: a JSON file in `flows/`, one step that starts it (a web request, a form, a queue message or a schedule) and the steps that follow. A backend declares it with a `flow` block, beside its `function` blocks, and `drift apply` ships it like any other function:

```hcl
flow "POST /orders" {
  file   = "flows/orders.flow.json"
  memory = "16MiB"
}
```

The flow's label must agree with the step that starts the flow, and the flow must declare every secret and variable the file reads. `drift file lint`, `drift plan` and `drift apply` refuse a file that disagrees, naming both sides. A schedule is the exception: its flow declares `cron`, equal to the file's own, and no other kind of flow may. A flow takes no `handler`, `dir`, `stream`, `response`, `concurrent` or `auth`.

A `function` block takes no `flow`: a flow is a block of its own, and a function that names one is refused with the block to write.

| Command | Description |
|---------|-------------|
| `drift flow new <name> --trigger http\|form\|queue\|cron` | Write `flows/<name>.flow.json`, the smallest valid flow for the way it is started, and print the `flow` block that declares it. `--route` sets the flow's route, or the queue's name. |
| `drift flow check <file>` | Check a flow file against the format the platform serves, which this machine keeps, and name each mistake by where it is in the file. Logged in, it then asks the platform whether the flow could be deployed. |
| `drift flow test <function>` | Run a flow once on the slice and see every step, the reply and the log. A dry run reads real data and writes nothing; `--live` writes, and asks first (`--yes` agrees). `--input <file>` (or `-`) is what a caller would send. |
| `drift flow show <function>` | Print the flow the platform holds for a function, as a file to redirect into `flows/`. `--version N` reads an earlier version. |

A slice that runs an older platform version cannot run flows. Deploying or testing one there changes nothing and says so.

### Backbone — data

| Command | Description |
|---------|-------------|
| `drift backbone secret set\|get\|delete` | Encrypted secrets (the key never reaches your code). `secret set KEY` asks for the value without showing it, or reads it from standard input, so it stays out of the shell history. |
| `drift backbone nosql write\|read\|list\|drop` | NoSQL collections. |
| `drift backbone sql list\|drop` | Per-slice SQLite databases. |
| `drift backbone queue push\|pop\|peek\|len\|drop` | Queues. |
| `drift backbone blob put\|get\|list\|delete` | Blob storage. |
| `drift backbone cache set\|get\|del\|exists` | Ephemeral cache. |
| `drift backbone lock acquire\|release\|renew` | Distributed locks. |
| `drift backbone status` | Backbone health and resource usage for the active slice. |

### Canvas — static sites

| Command | Description |
|---------|-------------|
| `drift canvas history [path]` | The live version of the site at `path` (`/` by default) and the earlier versions the slice keeps of it. |
| `drift canvas rollback <path> <#>` | Put an earlier version back: `1` is the one live before this one. The next `drift apply` publishes the folder again. |
| `drift canvas forget <path>` | Delete the earlier versions of the site. Asks first; `--yes` skips. |

A site is declared in the Driftfile (`canvas { site "/" { dir = "./site" } }`) and uploaded by `drift apply`, served same-origin with your functions. There is no separate deploy command. An apply uploads a site only when its files or its route differ from what the slice holds, and `drift plan` says which.

A `headers "*" { … }` block inside `site` sets headers on every page of it, and `headers "/drafts" { … }` on a part. A site may set three: `Strict-Transport-Security`, `X-Robots-Tag` and `Cache-Control`. A change of headers alone uploads no file.

`rate_limit_per_address = "30/min"` inside `edge` limits the requests of one visitor's address, beside the slice's own `rate_limit`, so that one busy visitor does not use up what all share. People behind one address share it. Taking the line out removes the limit.

### The Driftfile

| Command | Description |
|---------|-------------|
| `drift plan [env]` | Compare the Driftfile with the live slice: every difference, the monthly price before and after (quoted by the platform; where nothing is charged, an estimate at today's prices), whether the slice restarts, and what a removal could lose. It says whether each declared domain is verified and live, and lists the domains and SQL databases the slice holds that the file does not name. Changes nothing. `--out plan.json` records it. Marks and exit statuses are below. |
| `drift apply [env \| plan.json]` | Make the slice what the Driftfile says: create or resize it, asking before the price moves, before anything is removed and before any data could be lost, then deploy. Functions and workers whose source is unchanged are skipped; `--redeploy` deploys everything again. A file based on an older version than the slice's is refused, naming what changed since, who changed it and when; `--force` applies it over that. It closes with what the slice holds and the file does not name, and removes none of it. |
| `drift file pull [env]` | Bring the Driftfile up to the slice's newest version, after a change from a teammate or the Portal. It shows each block that differs with who last changed it and when, writes only on a yes or `--yes`, and stops rather than overwrite your own unapplied edits; `--discard-local` replaces them. With no Driftfile it writes the slice's (`--name` or `DRIFT_SLICE`). |
| `drift size` | Write what each function and worker has measured into the Driftfile's `memory` lines, shown as a diff. |
| `drift file new` | Write a starter Driftfile. |
| `drift file lint` | Validate the Driftfile exactly as `drift plan` would, without an account or its secrets. It works offline after the first contact with the platform, which gives this machine the format. |
| `drift file explain [block]` | Describe a block or attribute of the Driftfile format. |
| `drift file resolve [--env]` | Print what the file provisions: every booking, size and limit. |
| `drift file fmt [--write]` | Lay the file out canonically, keeping its comments. |
| `drift file benchmark` | What each function and worker has cost, measured by the slice, and what it should book. |

A plan marks each line: `+` added, `~` changed, `-` removed, `!` needs attention, `=` held by the slice and kept. `(default)` marks a value the file does not write.

`drift plan --exit-code` exits with 0 when the slice matches the file, 2 when it differs or does not exist yet, 3 when nothing differs but a fact could not be read, and 1 when the plan failed. Without the flag a difference exits 0. When more than one applies, the status is the first of 1, 2, 3 and 0, so a plan with both changes and an unread fact exits 2. The file that `--out` writes says which is which for a script: `verdict`, `changes`, `kept`, `unread`, `attention`, `notes`, `refusal`, `warnings` and `restart`.

A gate user whose password variable is not set keeps the password the slice holds. A new user needs one.

### Doctor

No account or session needed. `explain` and `codes` run offline: the registry of failure codes is compiled into the binary, so both answer during an outage. Bare `drift doctor` asks the platform, bounds every check, and reports one that cannot answer as `unknown` with the reason.

| Command | Description |
|---------|-------------|
| `drift doctor` | The checkup: one line per check, each starting with `ok`, `problem`, `unknown` or `skipped`. A problem carries its failure code and the fix the registry holds for it; an unknown or skipped line says why. The first check is the platform's component health, read from the same status feed that adds the "not your code" note to a 5xx. Exits 1 when any line is a problem. |
| `drift doctor explain <code>` | Expand a failure code such as `DRIFT-1006` into what happened and what to do. `drift-1006` and `1006` are the same question. A code numbered above the ones this binary knows says the binary may be older than the code and names `drift upgrade`. |
| `drift doctor codes` | List every failure code this binary can produce, with its meaning. |

### Migrate — leave another cloud

Free, read-only, and honest about the parts that don't fit. Drift never holds your
cloud credentials or your data — every command runs locally with your own provider
login. The first provider is Azure.

| Command | Description |
|---------|-------------|
| `drift migrate azure estimate -g <rg>` | Read-only: map an Azure resource group's cost to the equivalent Drift slice. |
| `drift migrate azure snapshot -g <rg> -o <dir>` | Read-only: pull function source (Python/Node, incl. Linux Consumption), Cosmos Mongo documents, blobs, queue messages (peeked, never dequeued), `$web` static sites, and app settings into a vendor-neutral folder you own. |
| `drift migrate azure transform -i <dir> -o <dir>` | Offline, deterministic: rewrite the export into a deployable Drift project (validated `Driftfile` + scaffolds). |
| `drift migrate azure apply -i <dir>` | Deploy the workspace (`-i`/`--in`, default `./drift_workspace`); hard-refuses around anything in `REFUSED.md` unless `--accept-refusals`. |

Anything that can't move is written to `REFUSED.md` with a reason; review it and
`REPORT.md` before deploying. Cosmos export needs `mongoexport`; Linux Consumption
source needs `squashfs-tools` — the tool prints the exact install if either is missing.

## Configuration

| Variable | Purpose |
|----------|---------|
| `NO_COLOR` | Disable coloured output. |
| `DRIFT_SDK_TAG` | The SDK release (such as `sdk/v0.18.0`) the CLI copies into a Node, Python, Ruby or PHP backend whose only dependency is the SDK. Unset, it copies the latest one. It does not change what a package manager, Go or Rust installs. |

Session tokens live in `~/.drift/session.json`. The formats the platform serves, the Driftfile's and the flow's, are kept beside it (`driftfile.schema.json`, `flow.schema.json`) and refreshed whenever a command reaches the platform, so a file is checked offline against the format last served.

## License

MIT — see [LICENSE](LICENSE).
