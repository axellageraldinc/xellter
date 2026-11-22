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
- kenari lists no embedding model in `/v1/models` as of 2026-11-22, so the pool stays empty until it does (its
  `/v1/embeddings` path exists and answers 401 without a key).
- Embedding spend is logged without a unit, so the saved-cost card counts it on the text side.
