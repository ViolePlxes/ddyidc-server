-- Offline DBA grant for the AI capability module (migration 076).
-- The runtime identity is granted per table by design: no DDL, no schema-wide
-- access, no other modules. Run this after 076_ai_module.sql is complete and
-- before the AI module is enabled in the admin panel.
--
--   mysql --defaults-file=/etc/ddyidc/dba.cnf < grant-ai-runtime.sql
--
-- Both loopback principals are covered because the installer may create the
-- runtime identity on either one. Privileges follow the module's real writes:
-- settings/account/key are updated in place, usage logs are pruned, plans are
-- the only deletable rows.

GRANT SELECT, INSERT, UPDATE ON system.ai_settings TO 'ddyidc_runtime'@'127.0.0.1';
GRANT SELECT, INSERT, UPDATE ON system.ai_plan TO 'ddyidc_runtime'@'127.0.0.1';
GRANT SELECT, INSERT, UPDATE ON system.ai_account TO 'ddyidc_runtime'@'127.0.0.1';
GRANT SELECT, INSERT, UPDATE ON system.ai_key TO 'ddyidc_runtime'@'127.0.0.1';
GRANT SELECT, INSERT, DELETE ON system.ai_usage_log TO 'ddyidc_runtime'@'127.0.0.1';
GRANT SELECT, INSERT, UPDATE ON system.ai_usage_daily TO 'ddyidc_runtime'@'127.0.0.1';
GRANT SELECT, INSERT, UPDATE ON system.ai_quota_sync TO 'ddyidc_runtime'@'127.0.0.1';
GRANT SELECT, INSERT, UPDATE ON system.ai_bills TO 'ddyidc_runtime'@'127.0.0.1';
GRANT SELECT, INSERT ON system.ai_reconcile_records TO 'ddyidc_runtime'@'127.0.0.1';
GRANT SELECT, INSERT ON system.ai_admin_audits TO 'ddyidc_runtime'@'127.0.0.1';

GRANT SELECT, INSERT, UPDATE ON system.ai_settings TO 'ddyidc_runtime'@'localhost';
GRANT SELECT, INSERT, UPDATE ON system.ai_plan TO 'ddyidc_runtime'@'localhost';
GRANT SELECT, INSERT, UPDATE ON system.ai_account TO 'ddyidc_runtime'@'localhost';
GRANT SELECT, INSERT, UPDATE ON system.ai_key TO 'ddyidc_runtime'@'localhost';
GRANT SELECT, INSERT, DELETE ON system.ai_usage_log TO 'ddyidc_runtime'@'localhost';
GRANT SELECT, INSERT, UPDATE ON system.ai_usage_daily TO 'ddyidc_runtime'@'localhost';
GRANT SELECT, INSERT, UPDATE ON system.ai_quota_sync TO 'ddyidc_runtime'@'localhost';
GRANT SELECT, INSERT, UPDATE ON system.ai_bills TO 'ddyidc_runtime'@'localhost';
GRANT SELECT, INSERT ON system.ai_reconcile_records TO 'ddyidc_runtime'@'localhost';
GRANT SELECT, INSERT ON system.ai_admin_audits TO 'ddyidc_runtime'@'localhost';

FLUSH PRIVILEGES;
