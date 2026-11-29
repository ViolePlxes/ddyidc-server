USE product;
-- Run while the application is stopped; the online path also applies this in
-- EnsureSpecsSchema (internal/product/repository/repository.go).
--
-- Upstream products keep one specification per supplier package (机型/CPU/内存), so the
-- single-specification unique index introduced by 20260913_single_product_spec no
-- longer applies. Locally delivered products are still enforced to hold exactly one
-- specification, in code (ReplaceSpecs refuses supplier-backed products and any
-- multi-row write outside the catalogue sync).
--
-- The archive table product_specs_before_single stays untouched.
ALTER TABLE product.product_specs ADD COLUMN package_key VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE product.product_specs ADD COLUMN upstream_config JSON NULL;
ALTER TABLE product.product_specs DROP INDEX uk_product_spec;
