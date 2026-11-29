-- One supplier product may now map to one local product per supplier package, so the
-- mapping identity gains the package key. Existing rows keep package_key = '' and keep
-- the line-level behaviour. Written idempotently: environments that already applied the
-- DDL simply record the step.
SET @add_package_key = IF(
  (SELECT COUNT(*) FROM information_schema.columns
    WHERE table_schema='product' AND table_name='upstream_products' AND column_name='package_key') = 0,
  "ALTER TABLE product.upstream_products ADD COLUMN package_key VARCHAR(64) NOT NULL DEFAULT ''",
  'SELECT 1');
PREPARE add_package_key FROM @add_package_key;
EXECUTE add_package_key;
DEALLOCATE PREPARE add_package_key;

SET @drop_supplier_product = IF(
  (SELECT COUNT(*) FROM information_schema.statistics
    WHERE table_schema='product' AND table_name='upstream_products'
      AND index_name='uk_supplier_upstream_product') > 0,
  'ALTER TABLE product.upstream_products DROP INDEX uk_supplier_upstream_product',
  'SELECT 1');
PREPARE drop_supplier_product FROM @drop_supplier_product;
EXECUTE drop_supplier_product;
DEALLOCATE PREPARE drop_supplier_product;

SET @add_supplier_package = IF(
  (SELECT COUNT(*) FROM information_schema.statistics
    WHERE table_schema='product' AND table_name='upstream_products'
      AND index_name='uk_supplier_upstream_package') = 0,
  'ALTER TABLE product.upstream_products ADD UNIQUE KEY uk_supplier_upstream_package (supplier_id, upstream_product_id, package_key)',
  'SELECT 1');
PREPARE add_supplier_package FROM @add_supplier_package;
EXECUTE add_supplier_package;
DEALLOCATE PREPARE add_supplier_package;
