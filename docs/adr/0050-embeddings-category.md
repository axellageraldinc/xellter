# 0050 — Embeddings is a preset category

Status: accepted

## Context
Apps that do retrieval need embeddings through the same gateway, with the same keys, ordering and eviction.

## Decision
`embeddings` is an eighth category (suggested preset name `embedding`), served on `POST /v1/embeddings`. It is
passed through like media: no body rewrite, no RTK. Unlike media it is billed per token, on the input only
(`tokenBilled`), so the usage log, daily cap and plan ledger work unchanged. There is no public leaderboard
wired in, so ranking is price only and every model is `unranked` (Best Quality lists nothing). Reference cost is
4000 input tokens. A catalog endpoint spelled `embedding` is read as `embeddings`.

## Consequences
- Models come from kenari's `/v1/models?modality=embedding` listing (not the default one), priced per 1M input tokens.
- Embedding spend is logged without a unit, so the saved-cost card counts it on the text side.
