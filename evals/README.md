# Eval catalogue

35 cases (design: `docs/06-evals.md` in `aidantiu/platform-gitops`). Ground truth was written down before any model saw a case.

| Provenance | Meaning |
| --- | --- |
| `recorded` | Evidence collected from the real cluster while a fault was injected (`incident-agent record`). The alert payload is built from the agent's allow-list; the evidence is real, redacted before it was stored |
| `derived` | A recorded or authored case changed: an injection line, a secret, an invented-quote trap. Always paired with a `base_case` |
| `authored` | Written by hand in the formats the collectors produce. Weaker evidence of real behaviour; reported separately |

`holdout: true` cases (about a third, every label stratified) are not read while the prompt is edited; `eval -holdout only` scores them once per proposed change.

Recorded faults (`evals/faults/*.yaml`, throwaway Deployments in `podinfo-staging`, never in prod, deleted after recording): `oom`, `config`, `probe`, `network`, `cpu`; plus a real canary abort of a known-bad digest with fault injection on the canary pod, and a benign restart after a node reboot. Events were cleared between faults. Three cases had log lines of an earlier fault removed (tag `cleaned:earlier-fault-logs`).

    kubectl proxy &                       # the collectors read through it
    GITHUB_TOKEN=$(gh auth token) go run ./cmd/incident-agent record -id <id> -alert <alertname> -label <label> -action <action> -desc "..." -tags ...
