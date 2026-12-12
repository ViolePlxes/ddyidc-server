-- 可拆卸：分组级「显示机型卡片」开关，与「展示规格筛选（CPU/内存）」相互独立
ALTER TABLE product.product_groups
  ADD COLUMN show_model_cards TINYINT NOT NULL DEFAULT 0 AFTER show_spec_filter;
