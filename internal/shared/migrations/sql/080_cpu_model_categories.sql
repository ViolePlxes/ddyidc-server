-- 可拆卸模块：机型分类（kkidc 专用展示层），删除本表即回到旧行为
CREATE TABLE IF NOT EXISTS product.cpu_model_categories (
  supplier_id BIGINT NOT NULL,
  cpu_model_id BIGINT NOT NULL,
  name VARCHAR(32) NOT NULL DEFAULT '',
  description VARCHAR(128) NOT NULL DEFAULT '',
  badge_text VARCHAR(16) NOT NULL DEFAULT '',
  badge_variant VARCHAR(16) NOT NULL DEFAULT '',
  sort INT NOT NULL DEFAULT 0,
  status TINYINT NOT NULL DEFAULT 1,
  updated_at DATETIME(3) NOT NULL,
  PRIMARY KEY (supplier_id, cpu_model_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
