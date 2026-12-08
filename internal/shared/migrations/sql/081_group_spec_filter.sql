-- 可拆卸：商品分组「展示规格筛选」开关（默认关闭），仅对开启的分组渲染机型/规格筛选
ALTER TABLE product.product_groups
  ADD COLUMN show_spec_filter TINYINT NOT NULL DEFAULT 0 AFTER badge_appearance;
