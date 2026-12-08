-- 网宿 CDN Pro 接入：上游账号区分 provider，域名增加最近一次部署任务 ID。
-- 与 migrations/20261208_cdnsell_wangsu.sql 保持同构；运行时只读，
-- DDL 只能由离线迁移执行（schema.MigrationsEnabled）。
--
-- 存量数据零影响：provider 默认 kingsoft，deploy_task_id 默认 NULL。
SET @add_provider = IF(
  (SELECT COUNT(*) FROM information_schema.columns
    WHERE table_schema='system' AND table_name='cdnsell_upstream_accounts' AND column_name='provider') = 0,
  "ALTER TABLE system.cdnsell_upstream_accounts ADD COLUMN provider VARCHAR(16) NOT NULL DEFAULT 'kingsoft' COMMENT 'kingsoft|wangsu'",
  "SELECT 1");
PREPARE add_provider_stmt FROM @add_provider;
EXECUTE add_provider_stmt;
DEALLOCATE PREPARE add_provider_stmt;

SET @add_deploy_task = IF(
  (SELECT COUNT(*) FROM information_schema.columns
    WHERE table_schema='system' AND table_name='cdnsell_domains' AND column_name='deploy_task_id') = 0,
  "ALTER TABLE system.cdnsell_domains ADD COLUMN deploy_task_id VARCHAR(64) NULL COMMENT '网宿最近一次部署任务ID'",
  "SELECT 1");
PREPARE add_deploy_task_stmt FROM @add_deploy_task;
EXECUTE add_deploy_task_stmt;
DEALLOCATE PREPARE add_deploy_task_stmt;
