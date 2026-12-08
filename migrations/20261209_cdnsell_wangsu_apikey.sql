USE system;
-- 网宿 CDN Pro 上传证书所需的账号 API Key（离线迁移副本，
-- 与 internal/shared/migrations/sql/078_cdnsell_wangsu_api_key.sql 同构）。
-- 运行前请停应用；在线路径会通过 078 步骤应用同样的 DDL。
--
-- 为什么要这一列：上游要求 newVersion.privateKey 必须用账号 API Key + 时间戳
-- 做 AES-CBC 加密（实测 400 InvalidKey），而 API Key 与 AccessKey/SecretKey 不是同一凭据。
-- 金山账号不需要，留空即可；DDL 幂等，可重复执行。
SET @add_api_key = IF(
  (SELECT COUNT(*) FROM information_schema.columns
    WHERE table_schema='system' AND table_name='cdnsell_upstream_accounts' AND column_name='api_key_encrypted') = 0,
  "ALTER TABLE system.cdnsell_upstream_accounts ADD COLUMN api_key_encrypted TEXT NULL COMMENT '网宿上传证书用的账号 API Key（加密存储）'",
  "SELECT 1");
PREPARE add_api_key_stmt FROM @add_api_key;
EXECUTE add_api_key_stmt;
DEALLOCATE PREPARE add_api_key_stmt;
