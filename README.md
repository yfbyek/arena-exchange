# Arena Exchange

> ⚠️ **Demo — no real funds.** Play money only: no real deposits, withdrawals, trading or gambling.

A demo crypto exchange (BTC-USDT) built to show a **correct, concurrent money system front to back**:
a double-entry MySQL ledger with idempotency and holds, an in-memory single-writer matching engine,
a Hertz HTTP API and a Next.js trading page. Work in progress: see `docs/PRD.md` and `docs/TECH-SPEC.md`.

```bash
make up && make migrate && make test
```
