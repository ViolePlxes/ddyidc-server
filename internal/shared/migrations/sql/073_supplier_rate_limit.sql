-- Per-supplier request admission: the platform keeps a minimum spacing between
-- calls to the same supplier host and a bounded queue wait. Both are now
-- operator-tunable from 供应商管理 so a supplier that starts rejecting traffic for
-- rate reasons can be slowed down (or the gate disabled) without a release.
ALTER TABLE `common`.`suppliers`
  ADD COLUMN `rate_limit_enabled` TINYINT(1) NOT NULL DEFAULT 1 COMMENT '是否启用上游请求准入限制',
  ADD COLUMN `rate_limit_interval_ms` INT NOT NULL DEFAULT 2000 COMMENT '同主机两次请求的最小间隔（毫秒）',
  ADD COLUMN `rate_limit_queue_ms` INT NOT NULL DEFAULT 60000 COMMENT '排队等待上限（毫秒），0=不等待';
