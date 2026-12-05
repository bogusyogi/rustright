# Request id: `RIGHTKIT_REQUEST_ID_FILE`

Status: contract, ADR-0002 (24 October 2026). Opt-in: when the variable is unset or empty the client
behaves exactly as before.

## What the client writes

When `RIGHTKIT_REQUEST_ID_FILE` names a file, the client (`rustright cargo ...`, a managed shim, or
`rustright run`) writes one JSON object there once it holds the request id: after the broker accepts
the SUBMIT, or when the SUBMIT's reply was lost and the client goes on under that id (it looks the job
up, and submits again under the same id if the broker never got it):

```json
{"schema":"rustright.request-ref.v1","requestId":"<broker request id>","submittedAt":"<ISO 8601 UTC>","workspace":"<absolute workspace>"}
```

- The write is atomic. The client writes a temporary file beside the target, flushes it, then
  renames it over the target (on Windows, a rename that replaces the existing file). A reader sees
  the previous file or the new one, never part of one.
- The parent directory must exist. The client never creates it.
- It is written once per request. After a broker restart the client watches the same journaled
  id, and the file is not rewritten. A client that hands off to a newer runtime submits a new
  request and writes the file again with the new id.
- If the file cannot be written, the client cancels the request and exits with
  `RK_REQUEST_ID_FILE` (exit 125). The message says whether the broker confirmed the cancel
  (`cancel confirmed`, `cancelConfirmed: true`, or `cancel not confirmed`, `cancelConfirmed:
  false`). Either way, treat that run as having no id. With `cancelConfirmed: false` the job may
  have run to completion (after a lost SUBMIT reply the cancel can find no job, and the client then
  submits under the same id); its result is not this run's result.
- The client never deletes the file. Use a fresh path per run, or remove the file before
  starting. A missing file means no id. Reject a file whose `submittedAt` is earlier than your own
  start: it is a previous run's.

## What the file is not

The file is a pointer, not an attestation. Anything that can write the path can write the file,
so a build record must not trust it on its own:

- Read the job's terminal state from the broker: the JSON job record from `rustright status
  <requestId>` (`state`, `exitCode`, `terminalAt`, `command`, `workspace`), not that command's
  process exit code, which is also nonzero on a transport failure.
- Cross-check the record's id, workspace and command against what was run. On Windows, normalise
  the path form (drive-letter case, separators) before comparing workspaces.
- For a qualifying exit, use the signed receipt of an attested run
  (`docs/contracts/attested-runs.md`) and `rustright verify-receipt`.
