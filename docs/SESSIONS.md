# Session reuse

New Orpheus sessions use `telegram/<workflow-id>`, for example
`telegram/common`. The external key stays
`<bot-id>/<workflow-id>/<chat-id>/<topic-id>/<generation>`.
Existing sessions keep their original namespace, including `telegram`.
Use both namespaces when searching across the upgrade. The connector
stores the namespace for retries and cancellation, including after a restart.

The first request selects a profile and sandbox template. A tag can
override either the profile alone or both values.

```yaml
profile: standard
sandbox_template: linux
profile_by_tag:
  fast:
    profile: quick
  deep:
    profile: thorough
    sandbox_template: large
```

Unknown tags have no effect. If recognized tags select different pairs,
send the request again with one tag. After admission the pair stays pinned
until `/new`. Later tags do not change it. If the workflow no longer permits
the selected pair, start a new dialog with `/new`.

## Follow-ups

While the agent is running, a follow-up can enter that run when the
session revision still matches, the token budget permits it and any files
can be prepared. Otherwise the request waits. After the run ends, reuse
the session if it supports further runs and the configuration and sandbox
are still usable. A lost context or exhausted budget requires a fresh session.

An accepted follow-up may still fail to reach the agent. Only a confirmed
`run_finished_before_delivery` rejection after normal completion qualifies
for transfer to a subsequent run. Never transfer withdrawn or previously
transferred follow-ups.

## Cancellation

Stop and reset drop queued work locally. Once submission starts, a known
run can be cancelled directly. If its ID is unknown, the connector looks
up the operation fingerprint after the POST ends. It repeats an empty
lookup once after a delay and never resubmits the old request. If Orpheus
commits after both reads, the old run can continue remotely. The reset
dialog cannot receive its output.
