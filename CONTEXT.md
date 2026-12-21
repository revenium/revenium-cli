# Revenium CLI — Agent Context

Machine-oriented reference for AI agents, scripts, and automation tools consuming the Revenium CLI.

## Authentication

Set your API key before use:

```bash
revenium config set key <your-api-key>
```

Or via environment variable:

```bash
export REVENIUM_API_KEY=<your-api-key>
```

Configuration is stored at `~/.config/revenium/config.yaml`.

## Output Modes

| Method | Example |
|---|---|
| `--output json` | `revenium sources list --output json` |
| `--output table` | `revenium sources list --output table` (default) |
| Environment variable | `REVENIUM_OUTPUT_FORMAT=json revenium sources list` |
| Legacy flag (hidden) | `revenium sources list --json` |

**Resolution order:** `--json` flag > `--output` flag > `REVENIUM_OUTPUT_FORMAT` env > default `table`.

### Field Filtering

Reduce response size with `--fields`:

`--fields` names column headers or top-level response keys, matched ignoring case, spaces and punctuation, in table and JSON output. A name that matches nothing is reported on stderr. When no name matches anything, a read command prints nothing and exits 4, and a command that has already made its change prints its full output and exits 0. Nested paths such as `organization.label` are not supported.

```bash
revenium sources list --output json --fields id,name
revenium sources list --fields id,name,status   # works with table output too
```

## Exit Codes

| Code | Meaning |
|---|---|
| 0 | Success |
| 1 | General / unknown error |
| 2 | Authentication error (401/403) |
| 3 | Resource not found (404), or a lookup that matched nothing |
| 4 | Validation error (400/422), or a lookup that matched several records |
| 5 | Network / connection failure |

In JSON mode, error responses include the exit code:

```json
{
  "error": "Resource not found",
  "status": 404,
  "exit_code": 3
}
```

## Dry Run

Preview any mutation without executing it:

```bash
revenium sources create --name "Test" --type API --dry-run --output json
```

Returns the action, resource, API path, and request body without making the API call. Always use `--dry-run` for mutating operations when validating agent-generated commands.

## Programmatic Discovery

Dump the full command tree as JSON:

```bash
revenium schema
```

Returns all commands, flags (with types and defaults), required markers, mutating annotations, and exit code definitions. Commands built on an undocumented endpoint, one no published Revenium API spec describes, carry `"undocumented": true` (today `logs system`, `logs system list` and `logs system get`). Use this for dynamic command discovery rather than parsing help text.

## Idiomatic Agent Usage

```bash
# Always use --output json for machine consumption
revenium sources list --output json

# Use --fields to minimize response size
revenium sources list --output json --fields id,name,status

# Preview mutations with --dry-run
revenium sources create --name "My API" --type API --dry-run --output json

# Execute mutations with --yes to skip confirmation prompts
revenium sources delete abc-123 --yes --output json

# Check exit codes for error handling
revenium sources get nonexistent-id --output json; echo $?
# Output: 3 (not found)

# Suppress non-error output with --quiet
revenium sources delete abc-123 --yes --quiet
```

## Resource Commands

All resources follow the same CRUD pattern:

```
revenium <resource> list [--page N] [--page-size N]
revenium <resource> get <id>
revenium <resource> create --name ... [--other-flags]
revenium <resource> update <id> --name ...
revenium <resource> delete <id> [--yes]
```

Resources: `sources`, `models`, `subscribers`, `subscriptions`, `products`, `tools`, `teams`, `users`, `anomalies`, `alerts`, `credentials`, `charts`, `jobs`, `guardrails`, `organizations`.

Sub-resources:

- `alerts budget` (CRUD)
- `models pricing` (CRUD)
- `teams prompt-capture` (get/set)
- `jobs outcome` (immutable; second call returns 409), `jobs roi`, `jobs transactions`, `jobs types`, `jobs conversion-funnel`, `jobs types guardrail` (get/set/delete; `set` updates the one `QUALITY_RATE` `THRESHOLD` / `LESS_THAN` anomaly rule scoped `TASK_TYPE IS <type>` or creates it, and refuses when two or more match, and refuses to create one beside another `QUALITY_RATE` floor rule (`THRESHOLD` with `LESS_THAN` or `LESS_THAN_OR_EQUAL_TO`) scoped to the type alone unless `--allow-other-quality-rules` is passed, while beside any other `QUALITY_RATE` rule scoped to the type alone it creates the guardrail and names that rule on stderr; the platform requires the job type's economics contract to declare a `quality_rate` metric with resolution `PER_JOB`, set with `jobs types economics set`, and `set` appends those steps to the platform's exit-4 rejection)
- `guardrails budget-rules` (CRUD; update is PATCH), `guardrails enforcement-rules get`, `guardrails enforcement-events list`
- `organizations tags`, `organizations children`

Lookup verbs (find-by-attribute): `subscribers lookup --email`, `users lookup --email`, `models lookup --name` (exact name ignoring case, `/` allowed, `--provider` narrows), `metrics completions get <transactionId>` (or the hashed id from `--json` output), and `metrics traces get <traceId>` (one trace in full, exit 3 when no trace has that id; `metrics traces --trace-id <id>` finds one within the last twelve months and reaches ids holding `/`), and `logs system get <log-id>` (one System log entry in full; exit 3 when the API cannot decode the id, exit 2 when this key cannot read it; the id is the ID column of `logs system list`, which reads an undocumented endpoint). A model or completion lookup prints the one match (one object under `--json`), exits 3 when nothing matches, and exits 4 listing the candidates on stderr when several match; it never picks one.

Method semantics: jobs and guardrails budget-rules use PATCH on update (only sent fields change). Organizations use PUT on update — the CLI does GET → merge → PUT for you, so you only pass the fields you want to change. Anomaly rules also use PUT on update, and the CLI does GET → merge → PUT, so `filters` and `minSampleCount` survive an update that does not name them; `anomalies update` and `jobs types guardrail set` both update this way.

## Stderr vs Stdout

- **stdout**: Data output (JSON or table)
- **stderr**: Errors, verbose logs (with `-v`, a failed call's `x-amzn-requestid` and its masked, truncated response body), confirmation prompts

This separation allows safe piping: `revenium sources list --output json | jq '.[] | .id'`
