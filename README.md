# incident-agent

An LLM incident agent for a GitOps Kubernetes platform. When a release goes bad, it turns the alert into a GitHub issue with cited, verified evidence, a one-line revert pull request, and a Telegram message with an **Approve** button. Typically 17 to 23 seconds after the alert.

It runs in production on a single-node k3s cluster (Raspberry Pi 4B) next to Argo CD, Argo Rollouts, Kyverno and kube-prometheus-stack. Public status: [ymnwri.com/homelab](https://ymnwri.com/homelab).

## Design rules

1. **The model classifies; the code decides.** The model picks a root-cause label from a fixed catalogue, a confidence, one sentence and quotes from the evidence. The **revert target is computed from Git history**, never taken from the model's text.
2. **Every citation is verified.** Each quote must appear verbatim in the evidence item it cites; unverifiable quotes are dropped, and an answer with none left is discarded (the incident is still published, in degraded mode).
3. **Evidence is fixed and untrusted.** Fixed collectors (alert, Rollout and AnalysisRuns, events, pod status, Prometheus, Loki error logs, Git history of the values file); everything is redacted (tokens, keys, addresses, e-mails) before it is sent, delimited, labelled trusted or untrusted, and trimmed to a token budget. The prompt says which evidence is missing, so a failed collector is not mistaken for a quiet system.
4. **It cannot act on its own.** Read-only Kubernetes RBAC. Its GitHub App can open an issue and a pull request of one shape (a required check in the GitOps repository rejects anything else). Nothing merges without the owner: a review in GitHub, or one tap in Telegram, after which GitHub auto-merges once every required check passes.
5. **No revert into a worse state.** A revert is proposed only if the Rollout is aborted *now* and the digest of the aborted update is the digest Git says is running (both learned the hard way in live drills).

## How it works

```mermaid
flowchart LR
  am[Alertmanager] -- webhook --> ingest[allow-list, dedupe, caps]
  ingest --> collect[fixed collectors]
  collect --> redact[redact, number E1..E8, budget]
  redact --> llm[one Groq request, strict JSON schema]
  llm --> validate[validate: enums, verbatim quotes]
  collect --> git[revert target from Git history]
  validate --> publish[issue, revert PR, Telegram message]
  git --> publish
  publish -. owner taps Approve .-> approve[owner review + GitHub auto-merge]
```

Model: `openai/gpt-oss-120b` on Groq (free tier, Zero Data Retention), temperature 0, one request per incident, about 2,000 to 3,500 tokens. If the model is unreachable, rate limited or wrong in shape, the issue is still created from the deterministic evidence.

## Evals

Two tiers, both in CI.

| Tier | What | When | Result |
| --- | --- | --- | --- |
| 1, invariants | Every case against 15 hostile fake models (invented quotes, secrets and links in the summary, a foreign digest, revert requests for non-releases, bad enums, oversize output, delimiter breaks, errors, 429s) and against stale-alert and already-reverted variants: no leak, no unverified citation, no revert from outside Git history, no revert in the wrong direction, no markup or mentions in published text | Every pull request (required) | 100% required; mutation tests show the gate fails when any safeguard is removed |
| 2, model quality | The labelled fault catalogue (45 cases: 7 recorded from real faults on the cluster, the rest authored or derived; a third held out) against the real model | Pull requests that touch the prompt or the evidence (after the owner approves the run), and nightly | Fails below 80% top-1, 5 points under the stored baseline, below 90% verified citations, or when any case could not be run |

Results, with their limits:
- 91% strict top-1 and 96% verified citations on the 45-case catalogue (prompt 2026-12-11.1); 83% on the first 35-case catalogue, on which the earlier prompt was tuned.
- One-tap approval from Telegram, one live run: the tap merged the revert 28 s later and staging was Healthy 54 s after the tap (n = 1; the owner's reaction time is not counted).
- A weak spot found and fixed: with thin evidence the model blamed a release. On 10 fresh cases written before the fix: 50% before, 90% after (n = 10). Controls with clear causes stayed correct.
- A deliberately broken prompt (always `node_pressure`) fails the CI gate at 12%; tier 1 alone cannot see it, which is why there are two tiers.
- Live drills on staging found four defects in the agent that no case had covered (a stale re-sent alert, a revert after Git was already reverted, a 30-minute cooldown, PR reuse); two were fixed with regression variants in tier 1, two are documented limits.

```
go test -race ./...                                                        # no network: every dependency is faked
go run ./cmd/incident-agent eval -mode tier1 -holdout include              # hostile models, must be 100%
GROQ_KEY_FILE=... go run ./cmd/incident-agent eval -mode live -runs 1      # real model, paced, token-capped
```

`evals/cases/*.json`: webhook, evidence, Git history, ground truth (written before the first run), provenance (recorded, derived, authored), tags. `incident-agent record` captures a case from the live cluster.

## Commands

| Command | What |
| --- | --- |
| `serve` | The agent: webhook receiver, pipeline, publishers, Telegram approval poller, `/metrics` |
| `eval` | Tier 1 and tier 2 evals, reports in Markdown and JSON, baseline file |
| `record` | Capture an eval case from the live cluster (through `kubectl proxy`), redacted |
| `status-push` | Push a curated public status snapshot of the cluster to the portfolio page |

Go, standard library only, no third-party modules.

## Supply chain

Merges to `main` build one linux/arm64 image, scan it with Trivy, sign the digest keyless with cosign (identity `https://github.com/aidantiu/incident-agent/.github/workflows/release.yml@refs/heads/main`) and attach SLSA provenance and an SPDX SBOM. The cluster's admission controller runs only digests that verify against that identity.

Apache-2.0.
