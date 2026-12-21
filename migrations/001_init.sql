-- 001_init.sql — schema + seed for Arena Exchange (TECH-SPEC §4).
-- 001_init.sql —— Arena Exchange 的表结构和初始数据（见 TECH-SPEC 第 4 节）。
--
-- Money columns are BIGINT in each asset's smallest unit (USDT scale 6, BTC scale 8). Never floats.
-- 金额列都是 BIGINT，单位是资产的最小单位（USDT 精度 6，BTC 精度 8），绝不用浮点数。

CREATE TABLE users (
  id            BIGINT PRIMARY KEY AUTO_INCREMENT,
  email         VARCHAR(255) NOT NULL UNIQUE,
  password_hash VARCHAR(255) NULL,                 -- v1 uses API keys only 第一版只用 API key
  status        ENUM('active','frozen') NOT NULL DEFAULT 'active',
  created_at    DATETIME(6) NOT NULL
);

CREATE TABLE api_keys (
  id         BIGINT PRIMARY KEY AUTO_INCREMENT,
  user_id    BIGINT NOT NULL,
  key_prefix CHAR(8) NOT NULL,                     -- shown to the user to recognise the key 给用户辨认用
  key_hash   CHAR(64) NOT NULL UNIQUE,             -- sha256 hex; plaintext never stored 只存哈希，不存明文
  plan       ENUM('free','pro') NOT NULL DEFAULT 'free',
  created_at DATETIME(6) NOT NULL,
  revoked_at DATETIME(6) NULL,
  KEY idx_user (user_id)
);

CREATE TABLE assets (
  code  VARCHAR(10) PRIMARY KEY,                   -- 'USDT', 'BTC'
  scale TINYINT NOT NULL                           -- decimals 小数位数
);

-- One row per (owner, asset, kind). System accounts use owner_id = 0, not NULL:
-- a UNIQUE index allows many NULLs, so NULL would not stop duplicate system accounts.
-- 每个（所有者，资产，类型）一行。系统账户的 owner_id 用 0 而不是 NULL：唯一索引允许多个 NULL，用 NULL 挡不住重复。
CREATE TABLE accounts (
  id         BIGINT PRIMARY KEY AUTO_INCREMENT,
  owner_type ENUM('user','system') NOT NULL,
  owner_id   BIGINT NOT NULL DEFAULT 0,
  asset      VARCHAR(10) NOT NULL,
  kind       ENUM('main','fee','faucet','genesis','game_house','settlement') NOT NULL DEFAULT 'main',
  UNIQUE KEY uq_owner_asset_kind (owner_type, owner_id, asset, kind)
);

-- Cached balance per account = Σ entries, updated in the same transaction as the entries.
-- Only the genesis account may go negative: its negative balance is all money ever issued (TECH-SPEC §3.1).
-- 每个账户的余额缓存 = 分录合计，和分录在同一事务里更新。只有创世账户能为负，它的负数就是发行的全部资金。
CREATE TABLE balances (
  account_id     BIGINT PRIMARY KEY,
  available      BIGINT NOT NULL DEFAULT 0,
  held           BIGINT NOT NULL DEFAULT 0,
  version        BIGINT NOT NULL DEFAULT 0,
  allow_negative BOOL   NOT NULL DEFAULT FALSE,
  CONSTRAINT chk_balance_nonneg CHECK (held >= 0 AND (available >= 0 OR allow_negative))
);

-- A journal is one money event; its entries sum to 0 per asset (double-entry).
-- idempotency_key is UNIQUE: inserting the same key twice fails with error 1062 → already done.
-- 一条 journal 是一次资金事件，它的分录按资产合计为 0（复式记账）。幂等键唯一：重复插入报 1062，说明已处理过。
CREATE TABLE journals (
  id              BIGINT PRIMARY KEY AUTO_INCREMENT,
  type            ENUM('faucet','hold','release','trade','fee','bet','payout','adjust') NOT NULL,
  ref_type        VARCHAR(32) NOT NULL,            -- 'order', 'trade', 'faucet', 'seed'
  ref_id          VARCHAR(64) NOT NULL,
  idempotency_key VARCHAR(128) NULL UNIQUE,        -- namespaced, e.g. order:<user_id>:<key> 带命名空间
  created_at      DATETIME(6) NOT NULL
);

CREATE TABLE entries (
  id         BIGINT PRIMARY KEY AUTO_INCREMENT,
  journal_id BIGINT NOT NULL,
  account_id BIGINT NOT NULL,
  asset      VARCHAR(10) NOT NULL,
  amount     BIGINT NOT NULL,                      -- + credit / − debit 正数入账，负数出账
  bucket     ENUM('available','held') NOT NULL,
  KEY idx_account (account_id, id),
  KEY idx_journal (journal_id)
);

CREATE TABLE orders (
  id              BIGINT PRIMARY KEY,              -- time-ordered id from internal/ids 按时间递增的 ID
  user_id         BIGINT NOT NULL,
  pair            VARCHAR(20) NOT NULL,            -- 'BTC-USDT'
  side            ENUM('buy','sell') NOT NULL,
  type            ENUM('limit','market') NOT NULL DEFAULT 'limit',
  price           BIGINT NULL,                     -- micro-USDT per 1 BTC 每 1 BTC 的价格（微 USDT）
  qty             BIGINT NOT NULL,                 -- sat 聪
  filled_qty      BIGINT NOT NULL DEFAULT 0,
  held_remaining  BIGINT NOT NULL DEFAULT 0,       -- what this order still holds (USDT for buy, BTC for sell) 本单仍冻结的金额
  status          ENUM('new','partially_filled','filled','cancelled','rejected') NOT NULL,
  client_order_id VARCHAR(64) NULL,
  created_at      DATETIME(6) NOT NULL,
  UNIQUE KEY uq_client (user_id, client_order_id),
  KEY idx_status (status, id),
  KEY idx_user (user_id, id)
);

CREATE TABLE trades (
  id             BIGINT PRIMARY KEY,
  pair           VARCHAR(20) NOT NULL,
  maker_order_id BIGINT NOT NULL,
  taker_order_id BIGINT NOT NULL,
  buy_order_id   BIGINT NOT NULL,
  sell_order_id  BIGINT NOT NULL,
  buyer_user_id  BIGINT NOT NULL,
  seller_user_id BIGINT NOT NULL,
  price          BIGINT NOT NULL,                  -- the maker's price 按 maker 价格成交
  qty            BIGINT NOT NULL,
  fee            BIGINT NOT NULL,                  -- micro-USDT paid by the seller 卖方付的手续费
  created_at     DATETIME(6) NOT NULL,
  KEY idx_buyer (buyer_user_id, id),
  KEY idx_seller (seller_user_id, id)
);

-- Events written in the same transaction as the money change; a relay (next step) would publish them.
-- 和资金变动同一事务写入的事件；以后由中继发布（下一步）。
CREATE TABLE outbox (
  event_id     CHAR(26) PRIMARY KEY,
  topic        VARCHAR(64) NOT NULL,
  key_         VARCHAR(64) NOT NULL,
  payload      JSON NOT NULL,
  created_at   DATETIME(6) NOT NULL,
  published_at DATETIME(6) NULL,
  KEY idx_unpublished (published_at, created_at)
);

-- ── Seed 初始数据 ────────────────────────────────────────────────────────────

INSERT INTO assets (code, scale) VALUES ('USDT', 6), ('BTC', 8);

-- System accounts with fixed ids 1–6 (tests and code may rely on these).
-- 系统账户固定 id 1–6（测试和代码可以依赖它们）。
INSERT INTO accounts (id, owner_type, owner_id, asset, kind) VALUES
  (1, 'system', 0, 'USDT', 'genesis'),
  (2, 'system', 0, 'BTC',  'genesis'),
  (3, 'system', 0, 'USDT', 'faucet'),
  (4, 'system', 0, 'BTC',  'faucet'),
  (5, 'system', 0, 'USDT', 'fee'),
  (6, 'system', 0, 'BTC',  'fee');

-- Issuance: genesis → faucet, 1,000,000,000 USDT (1e15 micro) and 100,000 BTC (1e13 sat).
-- 发行：创世 → 水龙头，10 亿 USDT 和 10 万 BTC。
INSERT INTO journals (id, type, ref_type, ref_id, idempotency_key, created_at)
VALUES (1, 'adjust', 'seed', 'issuance', 'seed:issuance', NOW(6));

INSERT INTO entries (journal_id, account_id, asset, amount, bucket) VALUES
  (1, 1, 'USDT', -1000000000000000, 'available'),
  (1, 3, 'USDT',  1000000000000000, 'available'),
  (1, 2, 'BTC',     -10000000000000, 'available'),
  (1, 4, 'BTC',      10000000000000, 'available');

INSERT INTO balances (account_id, available, held, allow_negative) VALUES
  (1, -1000000000000000, 0, TRUE),
  (2,    -10000000000000, 0, TRUE),
  (3,  1000000000000000, 0, FALSE),
  (4,    10000000000000, 0, FALSE),
  (5, 0, 0, FALSE),
  (6, 0, 0, FALSE);
