ALTER TABLE product.product_groups
  ADD COLUMN badge_text VARCHAR(32) NOT NULL DEFAULT '' AFTER icon,
  ADD COLUMN badge_variant VARCHAR(32) NOT NULL DEFAULT '' AFTER badge_text,
  ADD COLUMN badge_appearance VARCHAR(16) NOT NULL DEFAULT '' AFTER badge_variant;
