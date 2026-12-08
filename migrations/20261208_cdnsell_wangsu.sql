USE system;
-- 网宿 CDN Pro 接入（离线迁移副本，与 internal/shared/migrations/sql/077_cdnsell_wangsu.sql 同构）。
-- 运行前请停应用；在线路径会通过 077 步骤应用同样的 DDL。
--
-- 1) 上游账号区分 provider，存量金山数据默认 kingsoft，零影响。
-- 2) 域名表增加最近一次部署任务 ID（网宿部署是异步任务，便于排查）。
--
-- 两处 DDL 都是幂等的（先查 information_schema），重复执行安全。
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
