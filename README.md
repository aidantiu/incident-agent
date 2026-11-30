# incident-agent

Triage agent for [platform-gitops](https://github.com/aidantiu/platform-gitops): an Alertmanager alert or an aborted release becomes an incident issue with cited evidence, a revert pull request when a revert is the right fix, and one Telegram message. **Read-only: its only writes are an issue, a PR and a message; it never merges and never touches the cluster.**

Design: [docs/05-ai-pipeline.md](https://github.com/aidantiu/platform-gitops/blob/main/docs/05-ai-pipeline.md) and [ADR-0021](https://github.com/aidantiu/platform-gitops/blob/main/docs/adr/0021-incident-agent-design.md) in platform-gitops. Status: phase 5 wave D (live publishers: issue, revert PR, Telegram; `DRY_RUN=true` still prints instead of writing).

## How it works

1. Alertmanager posts a webhook (`POST /alert`, bearer token). Only a short allow-list of alerts for the podinfo environments starts an incident.
2. Fixed collectors read evidence: alert, Rollout and AnalysisRuns, events, Prometheus metrics, Loki error logs, the Git history of the environment's values file. Nothing is chosen by the model.
3. Everything is redacted (credentials, addresses, e-mails, query strings), numbered `E1..E7`, and trimmed to a token budget.
4. One request to Groq (`openai/gpt-oss-120b`, strict JSON schema, no tools): a root-cause label from a fixed catalogue, a confidence, one sentence, cited quotes, an action.
5. The answer is validated: every citation must quote its evidence item verbatim (unverifiable citations are dropped, none left means no answer). The **revert target is computed from Git history, never by the model.**
6. Failure of any model step means degraded mode: the issue is still created from the deterministic evidence.

## Develop

```
go test -race ./...                                   # no network: Groq, GitHub, Prometheus, Loki, Kubernetes are faked
go run ./cmd/incident-agent replay testdata/incidents/bad-release.json          # offline, canned answer
GROQ_KEY_FILE=~/.config/ymnwri/groq-api-key go run ./cmd/incident-agent replay -live -prompt testdata/incidents/*.json
```

`testdata/incidents/*.json` are recorded incidents (webhook, evidence, canned answer, strings that must never leave the agent). Standard library only, no third-party modules.

## Supply chain

Merges to `main` build one linux/arm64 image, scan it with Trivy, and sign the digest keyless with cosign (identity `https://github.com/aidantiu/incident-agent/.github/workflows/release.yml@refs/heads/main`) with SLSA provenance and an SPDX SBOM. The cluster only runs digests that verify against that identity.

Apache-2.0.
