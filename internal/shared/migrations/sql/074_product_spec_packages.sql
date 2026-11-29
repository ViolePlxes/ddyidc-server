-- Upstream products keep one specification per supplier package (机型/CPU/内存), so the
-- single-specification unique index from 20260913 no longer applies to them. Locally
-- delivered products are still enforced to hold exactly one specification in code.
-- Written idempotently: environments that already applied the DDL (or the runtime
-- repair path) simply record the step.
SET @add_package_key = IF(
  (SELECT COUNT(*) FROM information_schema.columns
    WHERE table_schema='product' AND table_name='product_specs' AND column_name='package_key') = 0,
  "ALTER TABLE product.product_specs ADD COLUMN package_key VARCHAR(64) NOT NULL DEFAULT ''",
  'SELECT 1');
PREPARE add_package_key FROM @add_package_key;
EXECUTE add_package_key;
DEALLOCATE PREPARE add_package_key;

SET @add_upstream_config = IF(
  (SELECT COUNT(*) FROM information_schema.columns
    WHERE table_schema='product' AND table_name='product_specs' AND column_name='upstream_config') = 0,
  'ALTER TABLE product.product_specs ADD COLUMN upstream_config JSON NULL',
  'SELECT 1');
PREPARE add_upstream_config FROM @add_upstream_config;
EXECUTE add_upstream_config;
DEALLOCATE PREPARE add_upstream_config;

SET @drop_single_spec_index = IF(
  (SELECT COUNT(*) FROM information_schema.statistics
    WHERE table_schema='product' AND table_name='product_specs' AND index_name='uk_product_spec') > 0,
  'ALTER TABLE product.product_specs DROP INDEX uk_product_spec',
  'SELECT 1');
PREPARE drop_single_spec_index FROM @drop_single_spec_index;
EXECUTE drop_single_spec_index;
DEALLOCATE PREPARE drop_single_spec_index;
