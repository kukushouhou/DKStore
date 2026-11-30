-- 0011_ignored_tags.sql
-- 支持单个容器记录多个已忽略的特定版本标签，并与版本号前缀锁定独立共存

ALTER TABLE ignore_rule ADD COLUMN ignored_tags_json TEXT;
