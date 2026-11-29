USE product;
-- Run while the application is stopped; the online path also applies this through
-- internal/shared/migrations/sql/075_upstream_package_mappings.sql.
--
-- A supplier product may now be connected once per package (one local product per
-- supplier package), so the mapping identity gains the package key. Existing rows keep
-- package_key = '' and the line-level behaviour they had.
ALTER TABLE product.upstream_products ADD COLUMN package_key VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE product.upstream_products DROP INDEX uk_supplier_upstream_product;
ALTER TABLE product.upstream_products
  ADD UNIQUE KEY uk_supplier_upstream_package (supplier_id, upstream_product_id, package_key);
