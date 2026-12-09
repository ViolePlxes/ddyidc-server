-- 可拆卸：分组级「商品字段显隐」配置，空字符串表示全部显示（默认）
ALTER TABLE product.product_groups
  ADD COLUMN spec_fields VARCHAR(255) NOT NULL DEFAULT '' AFTER show_spec_filter;
