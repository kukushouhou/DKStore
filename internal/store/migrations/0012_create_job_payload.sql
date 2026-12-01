-- 0012_create_job_payload.sql
-- 记录新建容器/项目任务的完整创建参数 JSON，以支持新建失败后的重试能力

ALTER TABLE update_job ADD COLUMN create_payload_json TEXT;
