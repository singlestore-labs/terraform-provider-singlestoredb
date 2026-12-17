# AGENTS.md

## Cursor Cloud specific instructions

This repository is a **Terraform provider** (Go plugin), not a web app. There are no Docker services or local databases to start. Development centers on building the provider binary and exercising it via Go tests or the Terraform CLI.

### Prerequisites (one-time VM setup)

- **Go 1.26+** — required by `go.mod`; the repo uses the Go toolchain directive.
- **Terraform CLI** — install from HashiCorp apt (`terraform` package) or [official install docs](https://developer.hashicorp.com/terraform/tutorials/aws-get-started/install-cli).
- **`make`** — used for all common tasks (see `Makefile` and `DEVELOPMENT.md`).

### Terraform dev overrides

Local development uses Terraform `dev_overrides` so `terraform plan` loads the locally built provider from `~/go/bin`. Configure once per session:

```bash
export HOME="${HOME:-/home/ubuntu}"
sed "s|\$HOME|${HOME}|g" .terraformrc_template > ~/.terraformrc
export TF_CLI_CONFIG_FILE="$HOME/.terraformrc"
export PATH="$HOME/go/bin:$PATH"
```

`direnv` (`.envrc`) does the same via `envsubst`, but `gettext`/`envsubst` may not be installed in all environments — `sed` works as a drop-in.

**Note:** `terraform init` is incompatible with `dev_overrides`; run `terraform plan` directly in `examples/` directories (see `DEVELOPMENT.md`).

### Common commands

| Task | Command |
|------|---------|
| Install provider binary | `make install` |
| Unit tests (mocked API) | `GOTOOLCHAIN=go1.26.11 make unit` |
| Integration tests (live cloud) | `make integration` — requires `TEST_SINGLESTOREDB_API_KEY`; provisions real resources |
| Lint | `GOTOOLCHAIN=go1.26.11 go install github.com/golangci/golangci-lint/cmd/golangci-lint@v1.63.4` then `golangci-lint run --fast ./...` |
| Format | `make format` |
| Git hooks | `make install-hooks` |

### Gotchas

1. **`PATH` must include `~/go/bin`** — `go install` places `terraform-provider-singlestoredb` and dev tools there; `make lint` invokes `golangci-lint` by name.
2. **`GOTOOLCHAIN=go1.26.11`** — avoids `go: no such tool "covdata"` when `make unit` merges coverage across packages, and ensures `golangci-lint` is built with Go ≥ 1.26 (required by `go.mod`).
3. **`make tools` before lint** — if `golangci-lint` was built with an older Go, reinstall it with `GOTOOLCHAIN=go1.26.11 go install ...` before running lint (see `Makefile` `tools` target).
4. **Authentication** — runtime uses `SINGLESTOREDB_API_KEY`; integration tests use `TEST_SINGLESTOREDB_API_KEY`. A read-only hello-world check: `terraform plan` in `examples/data-sources/singlestoredb_regions/`.
5. **No long-running server** — the “application” is the provider plugin invoked by Terraform or the Go test harness; there is no `dev` server to keep running.

## Adding or changing a resource

### Workflow

1. **Probe the Management API first.** Exercise create, read, each update, and delete (including during provisioning) by hand. Note quirks (omitted fields, ambiguous states, POST vs PATCH differences), time async operations, and repeat each POST to see what a retry returns.
2. **Write a short spec and get it reviewed (human or fresh subagent) before coding.** Keep it in the PR/issue description, not the repo. Cover endpoints and quirks, schema (Required/Optional/Computed, defaults, RequiresReplace, Sensitive, unknown at plan, equivalent spellings), create/update order, waits, read/drift, import, tests, and:
   - **Ownership:** what Read/Delete do when the remote object differs from state (especially singletons without their own ID).
   - **Unknown outcomes:** what Create saves and what the next apply/destroy does when a mutating call's result is unknown (lost response after retries, timed-out wait).
   - **Ambiguous responses:** how to tell "ours is in place" from "nothing is there" when one status means both.
   - **Timeouts** derived from probed timings.

   If a finding challenges a spec decision (including timeouts), update the spec and get it re-reviewed before changing code.
3. **Follow an existing resource.** `internal/provider/workspacegroups/resource.go` (~800 lines) is the reference for structure and size; split anything larger. Comments say why, not what. Add extra lookups, grace windows, or private state only for a spec-named scenario with a test.
4. **Keep PRs focused.** Shared refactors go in their own PR first. CI, coverage, and workflow changes never go in a feature PR.
5. **Review against the checklist, then get an independent review of spec + code before opening the PR.**
   - Always fix untracked remote objects, deletion of foreign objects, and wrong state. Recoverable cases with a clear error may be documented instead; record declines in the spec.
   - On a second finding in the same area, stop patching: rewrite its `state × response → action` decision table, re-check prior findings against it, then update the code.
   - Search for the same bug pattern elsewhere and fix every site together.
   - Keep a named regression test for every fixed finding.
6. **Commit in reviewable steps** (schema → create/read/delete → update → wait → docs) with subjects that say what changed.

### Checklist

**Plan time**
- Any attribute, including whole collections, can be unknown. Unknown is neither "changed" nor "empty": never send it to the API, and re-validate at apply time anything that was unknown at plan.
- Known-invalid configuration fails in `ModifyPlan`/`ValidateConfig`, not at apply.

**State consistency**
- After apply, every known planned value equals the stored value. Normalize API echoes (timestamp formats, dropped defaults, casing).
- For equivalent spellings (UUID case, PEM whitespace), keep the prior state value when the plan or API response is equivalent.
- Computed values the API omits (e.g. generated passwords) come from prior state. Generated credentials are `Sensitive`; docs note import cannot recover them.
- Attribute types match the API (integer seconds → `Int64`).
- **Create:** once the API returns an ID, set it in `resp.State` before returning any later error. A null state drops the resource and the next apply creates a duplicate; a set ID makes Terraform taint it and recreate it.
- **Update:** `resp.State` starts as prior state and is saved even on error, so write each new value only after its call succeeds. A failed follow-up call is never stored as success.

**Mutating calls**
- `util.NewHTTPClient` retries every method, including POST, on network errors, 429, and 5xx (except 501). A failed POST may have been applied, and a 409/"already exists" may be our own retried request; treat both as unknown outcomes per the spec.
- Other 4xx (except 408/409/429) mean nothing was applied.

**Read / drift / import**
- Objects deleted or terminated outside Terraform are removed from state, including terminal states signalled by fields other than `state`.
- If Read finds a foreign object in a shared/singleton slot that Delete would remove, drop it from state with a warning explaining the next apply and how to import.
- Read tolerates 404 for the same grace period as the post-create wait.
- Values that can change outside Terraform are refreshed on every read.
- Import fills everything Read can; document the rest.

**Waiting**
- Terminal states stop with a remediation message; 401/403 stop immediately; 404 gets a time-based grace; other errors (5xx, network, non-JSON 200) retry.
- "Stable" means consecutive readings in the same state.
- Wait on every condition the operation changed; ignore settings that change on their own.
- Polls are bounded by the timeout; timeout errors include the last observed state.
- Read, Delete, conflict handling, and waits share the same state predicates ("ours is in place", "nothing is in place").

**Tests**
- Test behavior and edge cases, not coverage; unit-test the wait decision table.
- The fake API can apply a request and then fail the response, to test unknown outcomes.
- Use `terraform_data` (its `output` is unknown at plan on create) to test unknown-at-plan handling.
- The SDK harness hides warnings; test them by calling the resource method directly with a `tfsdk.State` built from the schema.

**Hygiene**
- No local artifacts committed.
- Regenerate docs with `TF_CLI_CONFIG_FILE=/dev/null make generate`; update `CHANGELOG.md` and `README.md`.
- Do not rebase or force-push while a PR is under review (review replies cite commit hashes).
