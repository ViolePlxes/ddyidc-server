-- AI 模块卸载脚本（不可逆，执行前必须备份）
--
-- 前置条件：先删掉 main.go 里的四行 AI 注册（import、NewService/EnsureSchema、
-- RegisterHandlers、cron Start），否则进程启动后会因缺表报错。
--
-- 表全部在 system 库，ai_ 前缀，与主系统其他表无外键依赖。

DROP TABLE IF EXISTS `system`.`ai_usage_log`;
DROP TABLE IF EXISTS `system`.`ai_usage_daily`;
DROP TABLE IF EXISTS `system`.`ai_quota_sync`;
DROP TABLE IF EXISTS `system`.`ai_bills`;
DROP TABLE IF EXISTS `system`.`ai_key`;
DROP TABLE IF EXISTS `system`.`ai_account`;
DROP TABLE IF EXISTS `system`.`ai_plan`;
DROP TABLE IF EXISTS `system`.`ai_reconcile_records`;
DROP TABLE IF EXISTS `system`.`ai_admin_audits`;
DROP TABLE IF EXISTS `system`.`ai_settings`;

-- 迁移历史保留（system.schema_migrations 属平台资产，不随模块删除）。
-- 若确需彻底回退到 076 之前，请按平台的迁移回滚流程单独处理。
