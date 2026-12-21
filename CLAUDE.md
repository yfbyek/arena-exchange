# Rules for Claude Code — Arena Exchange

Read `docs/TECH-SPEC.md` (how) and `docs/PRD.md` (what) before any change. The current build plan is
`docs/superpowers/plans/2026-12-21-arena-exchange-2day.md`. Where `docs/GUIDE.md` or `docs/SPEC.md` differ
from TECH-SPEC (paths, go.work, ulid, MySQL 8.4/3306), TECH-SPEC wins.

- Follow TECH-SPEC. If a change contradicts it, update TECH-SPEC in the same commit.
- Money: `int64` in the smallest unit, never floats; double-entry (entries sum to 0 per asset); idempotent by
  namespaced key; outbox row in the same transaction. Never change a balance outside `internal/ledger`.
- Units: USDT scale 6, BTC scale 8, tick 10_000, lot 10_000, quote = (price/10_000)*(qty/10_000), fee 10 bps floor.
- JSON amounts and IDs are strings. Errors: `{"error":{"code","message","request_id"}}`.
- Every new endpoint: openapi entry (`docs/openapi.yaml`), validation, error code, test.
- Never log secrets, API keys or bodies on `/auth/*`. Never commit `.env`.
- Don't run `go mod tidy`/`go get` inside a lane worktree; deps are pinned in `internal/deps`.
- `ledger.(*Ledger).ReleaseHold` and `engine.(*Book).rest` are written by the owner. Don't fill them in.
- **Comments are bilingual: English first, then 中文.** Every exported identifier, every money path and every
  non-obvious decision gets a short "what + why" comment, written for a junior reader.
- Run `make lint && make test` before committing. MySQL: `make up && make migrate` (port 3307).
