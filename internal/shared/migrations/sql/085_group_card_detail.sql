-- 可拆卸：分组级「线路卡片详情」文案（最多 3 条，逗号分隔），空字符串表示未配置、前端回退默认文案
ALTER TABLE product.product_groups
  ADD COLUMN card_tags VARCHAR(255) NOT NULL DEFAULT '' AFTER spec_fields;
