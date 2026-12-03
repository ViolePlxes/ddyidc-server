-- AI 能力模块 DDL（system 库，全部 ai_ 前缀，可整体移除）
-- 与 internal/shared/migrations/sql/076_ai_module.sql 保持同构：
-- 运行时只读，DDL 只能由离线迁移执行（schema.MigrationsEnabled）。

CREATE TABLE IF NOT EXISTS `system`.`ai_settings` (
  `id` bigint unsigned NOT NULL,
  `enabled` tinyint(1) NOT NULL DEFAULT 0,
  `upstream_base_url` varchar(200) NOT NULL DEFAULT '',
  `ak_encrypted` text NOT NULL,
  `sk_encrypted` text NOT NULL,
  `infer_base_url` varchar(200) NOT NULL DEFAULT '',
  `infer_path` varchar(120) NOT NULL DEFAULT '/v1/chat/completions',
  `embeddings_path` varchar(120) NOT NULL DEFAULT '/v1/embeddings',
  `models_path` varchar(120) NOT NULL DEFAULT '/v1/models',
  `infer_auth_header` varchar(40) NOT NULL DEFAULT 'Authorization',
  `infer_auth_prefix` varchar(40) NOT NULL DEFAULT 'Bearer ',
  `upstream_qps` int NOT NULL DEFAULT 1,
  `request_timeout_ms` int NOT NULL DEFAULT 60000,
  `stream_idle_timeout_ms` int NOT NULL DEFAULT 60000,
  `markup` decimal(10,4) NOT NULL DEFAULT 1.0000,
  `overage_enabled` tinyint(1) NOT NULL DEFAULT 1,
  `model_map` json NOT NULL,
  `notify_channels` json NOT NULL,
  `log_retention_days` int NOT NULL DEFAULT 90,
  `created_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  `updated_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='AI 模块设置';

CREATE TABLE IF NOT EXISTS `system`.`ai_plan` (
  `id` bigint unsigned NOT NULL,
  `name` varchar(100) NOT NULL,
  `monthly_tokens` bigint NOT NULL DEFAULT 0,
  `price` decimal(14,2) NOT NULL DEFAULT 0.00,
  `over_price_per_1k` decimal(14,6) NOT NULL DEFAULT 0.000000,
  `model_scope` json NOT NULL,
  `status` tinyint(1) NOT NULL DEFAULT 1,
  `sort` int NOT NULL DEFAULT 0,
  `created_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  `updated_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  KEY `idx_ai_plan_status` (`status`,`sort`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='AI 套餐';

CREATE TABLE IF NOT EXISTS `system`.`ai_account` (
  `id` bigint unsigned NOT NULL,
  `uid` bigint unsigned NOT NULL,
  `status` tinyint NOT NULL DEFAULT 0 COMMENT '0未开通 1正常 2欠费停用 3手动停用',
  `plan_id` bigint unsigned NOT NULL DEFAULT 0,
  `quota_month` bigint NOT NULL DEFAULT 0 COMMENT '每月 token 额度，0=不限',
  `quota_used` bigint NOT NULL DEFAULT 0,
  `period` varchar(7) NOT NULL DEFAULT '' COMMENT 'YYYY-MM',
  `reset_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  `overage_tokens` bigint NOT NULL DEFAULT 0,
  `upstream_llm_id` varchar(64) NOT NULL DEFAULT '',
  `note` varchar(255) NOT NULL DEFAULT '',
  `created_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  `updated_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_ai_account_uid` (`uid`),
  KEY `idx_ai_account_status` (`status`,`reset_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='AI 服务账户';

CREATE TABLE IF NOT EXISTS `system`.`ai_key` (
  `id` bigint unsigned NOT NULL,
  `uid` bigint unsigned NOT NULL,
  `name` varchar(64) NOT NULL,
  `key_prefix` varchar(16) NOT NULL,
  `key_hash` char(64) NOT NULL,
  `upstream_key_id` varchar(64) NOT NULL DEFAULT '',
  `upstream_quota_id` varchar(64) NOT NULL DEFAULT '',
  `upstream_key_encrypted` text NOT NULL,
  `expires_at` datetime DEFAULT NULL,
  `ip_allowlist` json NOT NULL,
  `status` tinyint NOT NULL DEFAULT 1,
  `last_used_at` datetime DEFAULT NULL,
  `deleted` tinyint(1) NOT NULL DEFAULT 0,
  `created_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  `updated_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_ai_key_hash` (`key_hash`),
  KEY `idx_ai_key_uid` (`uid`,`deleted`),
  KEY `idx_ai_key_upstream` (`upstream_key_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='客户 API Key';

CREATE TABLE IF NOT EXISTS `system`.`ai_usage_log` (
  `id` bigint unsigned NOT NULL,
  `uid` bigint unsigned NOT NULL,
  `key_id` bigint unsigned NOT NULL,
  `request_id` varchar(64) NOT NULL,
  `model` varchar(64) NOT NULL DEFAULT '',
  `upstream_model` varchar(64) NOT NULL DEFAULT '',
  `prompt_tokens` bigint NOT NULL DEFAULT 0,
  `completion_tokens` bigint NOT NULL DEFAULT 0,
  `total_tokens` bigint NOT NULL DEFAULT 0,
  `status_code` smallint NOT NULL DEFAULT 0,
  `latency_ms` int NOT NULL DEFAULT 0,
  `duration_ms` int NOT NULL DEFAULT 0,
  `usage_source` varchar(16) NOT NULL DEFAULT 'none',
  `stream` tinyint(1) NOT NULL DEFAULT 0,
  `cost` decimal(14,6) NOT NULL DEFAULT 0.000000,
  `billed` decimal(14,6) NOT NULL DEFAULT 0.000000,
  `created_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_ai_usage_request` (`request_id`),
  KEY `idx_ai_usage_uid_time` (`uid`,`created_at`),
  KEY `idx_ai_usage_key_time` (`key_id`,`created_at`),
  KEY `idx_ai_usage_created` (`created_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='AI 调用明细';

CREATE TABLE IF NOT EXISTS `system`.`ai_usage_daily` (
  `id` bigint unsigned NOT NULL,
  `uid` bigint unsigned NOT NULL,
  `day` date NOT NULL,
  `requests` bigint NOT NULL DEFAULT 0,
  `prompt_tokens` bigint NOT NULL DEFAULT 0,
  `completion_tokens` bigint NOT NULL DEFAULT 0,
  `total_tokens` bigint NOT NULL DEFAULT 0,
  `cost` decimal(14,6) NOT NULL DEFAULT 0.000000,
  `billed` decimal(14,6) NOT NULL DEFAULT 0.000000,
  `updated_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_ai_usage_daily` (`uid`,`day`),
  KEY `idx_ai_usage_daily_day` (`day`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='AI 用量日汇总';

CREATE TABLE IF NOT EXISTS `system`.`ai_quota_sync` (
  `id` bigint unsigned NOT NULL,
  `uid` bigint unsigned NOT NULL,
  `key_id` bigint unsigned NOT NULL,
  `target_type` varchar(16) NOT NULL DEFAULT 'KEY',
  `target_id` varchar(64) NOT NULL,
  `action` varchar(16) NOT NULL DEFAULT 'upsert',
  `rules` json NOT NULL,
  `status` varchar(16) NOT NULL DEFAULT 'pending',
  `retry` int NOT NULL DEFAULT 0,
  `last_error` varchar(500) NOT NULL DEFAULT '',
  `next_retry_at` datetime DEFAULT NULL,
  `created_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  `updated_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_ai_quota_target` (`target_id`,`action`),
  KEY `idx_ai_quota_status` (`status`,`next_retry_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='额度同步队列';

CREATE TABLE IF NOT EXISTS `system`.`ai_bills` (
  `id` bigint unsigned NOT NULL,
  `uid` bigint unsigned NOT NULL,
  `period` varchar(7) NOT NULL,
  `bill_type` varchar(16) NOT NULL,
  `tokens` bigint NOT NULL DEFAULT 0,
  `amount` decimal(14,2) NOT NULL DEFAULT 0.00,
  `status` varchar(16) NOT NULL DEFAULT 'pending',
  `charge_ref` varchar(64) NOT NULL DEFAULT '',
  `notes` varchar(255) NOT NULL DEFAULT '',
  `created_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  `updated_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_ai_bill_period` (`uid`,`period`,`bill_type`),
  KEY `idx_ai_bill_status` (`status`,`period`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='AI 月度账单';

CREATE TABLE IF NOT EXISTS `system`.`ai_reconcile_records` (
  `id` bigint unsigned NOT NULL,
  `run_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  `upstream_total` int NOT NULL DEFAULT 0,
  `local_total` int NOT NULL DEFAULT 0,
  `upstream_only` json NOT NULL,
  `local_only` json NOT NULL,
  `status` varchar(16) NOT NULL DEFAULT 'ok',
  PRIMARY KEY (`id`),
  KEY `idx_ai_reconcile_run` (`run_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='上游对账记录';

CREATE TABLE IF NOT EXISTS `system`.`ai_admin_audits` (
  `id` bigint unsigned NOT NULL,
  `admin_id` bigint unsigned NOT NULL,
  `action` varchar(50) NOT NULL,
  `target` varchar(100) NOT NULL DEFAULT '',
  `payload` json NOT NULL,
  `operator_ip` varchar(45) NOT NULL DEFAULT '',
  `created_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  KEY `idx_ai_audit_admin` (`admin_id`,`created_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='AI 管理端审计';

INSERT INTO `system`.`ai_settings` (`id`,`enabled`,`ak_encrypted`,`sk_encrypted`,`model_map`,`notify_channels`)
VALUES (1,0,'','','{}','{}')
ON DUPLICATE KEY UPDATE `id`=`id`;
