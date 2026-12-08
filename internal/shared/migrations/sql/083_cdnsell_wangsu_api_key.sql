-- 网宿上传证书需要账号 API Key（控制台「API 密钥」生成）对私钥做 AES-CBC 加密。
-- 它与 AccessKey/SecretKey 是不同凭据，单独加密存一列；金山账号留空即可。
--
-- 与 migrations/20261208_cdnsell_wangsu_apikey.sql 同构；运行时只读，
-- DDL 只能由离线迁移执行（schema.MigrationsEnabled）。
SET @add_api_key = IF(
  (SELECT COUNT(*) FROM information_schema.columns
    WHERE table_schema='system' AND table_name='cdnsell_upstream_accounts' AND column_name='api_key_encrypted') = 0,
  "ALTER TABLE system.cdnsell_upstream_accounts ADD COLUMN api_key_encrypted TEXT NULL COMMENT '网宿上传证书用的账号 API Key（加密存储）'",
  "SELECT 1");
PREPARE add_api_key_stmt FROM @add_api_key;
EXECUTE add_api_key_stmt;
DEALLOCATE PREPARE add_api_key_stmt;
