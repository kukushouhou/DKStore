-- 0013_notification_channels.sql
-- 多实例通知渠道配置表（配置密文存储在 secret 表中，对齐「到期提醒助手」通知体系）

CREATE TABLE notification_channel (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  delivery_key TEXT NOT NULL UNIQUE,
  type         TEXT NOT NULL,
  name         TEXT NOT NULL,
  enabled      INTEGER NOT NULL DEFAULT 1,
  secret_ref   TEXT REFERENCES secret(id) ON DELETE SET NULL,
  config_json  TEXT,
  created_at   INTEGER NOT NULL DEFAULT (unixepoch()),
  updated_at   INTEGER NOT NULL DEFAULT (unixepoch())
);
