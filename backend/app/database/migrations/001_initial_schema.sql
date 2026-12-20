-- 001: initial trade tracker schema.

-- 001: trackers — one cash + trade ledger per strategy run.

CREATE TABLE IF NOT EXISTS trackers (
    id CHAR(26) NOT NULL,
    `key` VARCHAR(128) NOT NULL,
    mode ENUM('live','backtest') NOT NULL,
    name VARCHAR(255) NOT NULL,
    strategy_name VARCHAR(255) NULL,
    run_id VARCHAR(128) NULL,
    broker_account VARCHAR(128) NULL,
    base_currency CHAR(3) NOT NULL DEFAULT 'USD',
    started_at DATETIME(3) NOT NULL,
    ended_at DATETIME(3) NULL,
    meta JSON NULL,
    notes TEXT NULL,
    tags JSON NULL,
    archived TINYINT(1) NOT NULL DEFAULT 0,
    valuation_dirty_from DATE NULL,
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    last_seen_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uniq_trackers_key (`key`),
    KEY idx_trackers_mode_archived (mode, archived),
    KEY idx_trackers_valuation_dirty_from (valuation_dirty_from)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- 002: entries (lots) and their SL/TP change history.

CREATE TABLE IF NOT EXISTS entries (
    id CHAR(26) NOT NULL,
    tracker_id CHAR(26) NOT NULL,
    external_id VARCHAR(255) NULL,
    order_ref VARCHAR(128) NULL,
    symbol VARCHAR(32) NOT NULL,
    side ENUM('LONG','SHORT') NOT NULL,
    quantity DECIMAL(20,6) NOT NULL,
    remaining_quantity DECIMAL(20,6) NOT NULL,
    entry_price DECIMAL(20,6) NOT NULL,
    entry_time DATETIME(3) NOT NULL,
    commission DECIMAL(20,6) NOT NULL DEFAULT 0,
    initial_sl DECIMAL(20,6) NULL,
    initial_tp DECIMAL(20,6) NULL,
    current_sl DECIMAL(20,6) NULL,
    current_tp DECIMAL(20,6) NULL,
    status ENUM('OPEN','PARTIALLY_CLOSED','CLOSED') NOT NULL DEFAULT 'OPEN',
    source ENUM('live','backtest','manual') NOT NULL DEFAULT 'manual',
    notes TEXT NULL,
    tags JSON NULL,
    deleted_at DATETIME(3) NULL,
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uniq_entries_tracker_external_id (tracker_id, external_id),
    KEY idx_entries_tracker_symbol_status (tracker_id, symbol, status),
    KEY idx_entries_tracker_order_ref (tracker_id, order_ref),
    KEY idx_entries_tracker_entry_time (tracker_id, entry_time),
    CONSTRAINT fk_entries_tracker FOREIGN KEY (tracker_id) REFERENCES trackers (id) ON DELETE RESTRICT ON UPDATE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS entry_sl_tp_history (
    id CHAR(26) NOT NULL,
    entry_id CHAR(26) NOT NULL,
    field ENUM('SL','TP') NOT NULL,
    old_price DECIMAL(20,6) NULL,
    new_price DECIMAL(20,6) NULL,
    changed_at DATETIME(3) NOT NULL,
    source ENUM('framework','user') NOT NULL,
    PRIMARY KEY (id),
    KEY idx_entry_sl_tp_history_entry_changed (entry_id, changed_at),
    CONSTRAINT fk_entry_sl_tp_history_entry FOREIGN KEY (entry_id) REFERENCES entries (id) ON DELETE RESTRICT ON UPDATE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- 003: exits — one row per (exit fill, entry) allocation.

CREATE TABLE IF NOT EXISTS exits (
    id CHAR(26) NOT NULL,
    tracker_id CHAR(26) NOT NULL,
    entry_id CHAR(26) NOT NULL,
    external_id VARCHAR(255) NULL,
    quantity DECIMAL(20,6) NOT NULL,
    price DECIMAL(20,6) NOT NULL,
    exit_time DATETIME(3) NOT NULL,
    commission DECIMAL(20,6) NOT NULL DEFAULT 0,
    reason ENUM('SL','TP','MANUAL','UNKNOWN') NOT NULL DEFAULT 'UNKNOWN',
    reason_source ENUM('INFERRED','EXPLICIT','BROKER','MANUAL') NOT NULL DEFAULT 'INFERRED',
    source ENUM('live','backtest','manual') NOT NULL DEFAULT 'manual',
    realized_pnl DECIMAL(20,6) NOT NULL DEFAULT 0,
    realized_r DECIMAL(20,12) NULL,
    notes TEXT NULL,
    deleted_at DATETIME(3) NULL,
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uniq_exits_tracker_external_entry (tracker_id, external_id, entry_id),
    KEY idx_exits_entry (entry_id),
    KEY idx_exits_tracker_entry (tracker_id, entry_id),
    KEY idx_exits_tracker_exit_time (tracker_id, exit_time),
    CONSTRAINT fk_exits_tracker FOREIGN KEY (tracker_id) REFERENCES trackers (id) ON DELETE RESTRICT ON UPDATE RESTRICT,
    CONSTRAINT fk_exits_entry FOREIGN KEY (entry_id) REFERENCES entries (id) ON DELETE RESTRICT ON UPDATE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- 004: cash_flows — deposits, withdrawals, dividends, adjustments.
-- `external` is derived in code (DEPOSIT/WITHDRAWAL) and not stored.

CREATE TABLE IF NOT EXISTS cash_flows (
    id CHAR(26) NOT NULL,
    tracker_id CHAR(26) NOT NULL,
    type ENUM('DEPOSIT','WITHDRAWAL','DIVIDEND','ADJUSTMENT') NOT NULL,
    amount DECIMAL(20,6) NOT NULL,
    occurred_at DATETIME(3) NOT NULL,
    symbol VARCHAR(32) NULL,
    external_id VARCHAR(255) NULL,
    note TEXT NULL,
    deleted_at DATETIME(3) NULL,
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uniq_cash_flows_tracker_external_id (tracker_id, external_id),
    KEY idx_cash_flows_tracker_occurred (tracker_id, occurred_at),
    CONSTRAINT fk_cash_flows_tracker FOREIGN KEY (tracker_id) REFERENCES trackers (id) ON DELETE RESTRICT ON UPDATE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- 005: audit_log — before/after snapshots written in the same tx as each mutation.

CREATE TABLE IF NOT EXISTS audit_log (
    id CHAR(26) NOT NULL,
    tracker_id CHAR(26) NOT NULL,
    entity_type VARCHAR(32) NOT NULL,
    entity_id CHAR(26) NOT NULL,
    action ENUM('CREATE','UPDATE','DELETE') NOT NULL,
    `before` JSON NULL,
    `after` JSON NULL,
    at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    actor ENUM('api','ui','framework') NOT NULL DEFAULT 'api',
    PRIMARY KEY (id),
    KEY idx_audit_log_tracker_at (tracker_id, at),
    KEY idx_audit_log_entity (entity_type, entity_id, at),
    CONSTRAINT fk_audit_log_tracker FOREIGN KEY (tracker_id) REFERENCES trackers (id) ON DELETE RESTRICT ON UPDATE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- 006: market data caches, daily valuation rows, and idempotency replay store.

CREATE TABLE IF NOT EXISTS daily_closes (
    symbol VARCHAR(32) NOT NULL,
    trade_date DATE NOT NULL,
    `close` DECIMAL(20,6) NOT NULL,
    fetched_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (symbol, trade_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS tracker_daily (
    tracker_id CHAR(26) NOT NULL,
    trade_date DATE NOT NULL,
    cash DECIMAL(20,6) NOT NULL,
    positions_value DECIMAL(20,6) NOT NULL,
    equity DECIMAL(20,6) NOT NULL,
    external_flow DECIMAL(20,6) NOT NULL DEFAULT 0,
    daily_return DECIMAL(20,12) NOT NULL DEFAULT 0,
    flags JSON NULL,
    computed_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (tracker_id, trade_date),
    CONSTRAINT fk_tracker_daily_tracker FOREIGN KEY (tracker_id) REFERENCES trackers (id) ON DELETE RESTRICT ON UPDATE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS market_days (
    trade_date DATE NOT NULL,
    status VARCHAR(32) NOT NULL,
    is_trading_day TINYINT(1) NOT NULL,
    session_close_utc DATETIME(3) NULL,
    fetched_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (trade_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS idempotency_keys (
    `key` VARCHAR(255) NOT NULL,
    method VARCHAR(16) NOT NULL,
    path VARCHAR(255) NOT NULL,
    request_hash CHAR(64) NOT NULL,
    status_code SMALLINT UNSIGNED NOT NULL,
    response_body JSON NULL,
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (`key`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
