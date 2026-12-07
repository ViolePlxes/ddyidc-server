ALTER TABLE billing.bill_items
  ADD COLUMN customer_id BIGINT NOT NULL DEFAULT 0 AFTER bill_id,
  ADD COLUMN order_id BIGINT NOT NULL DEFAULT 0 AFTER customer_id,
  ADD COLUMN order_item_id BIGINT NOT NULL DEFAULT 0 AFTER order_id,
  ADD COLUMN kind VARCHAR(24) NOT NULL DEFAULT '' AFTER order_item_id,
  ADD COLUMN ref_reversal_of BIGINT NOT NULL DEFAULT 0 AFTER amount,
  ADD UNIQUE KEY uk_bill_item_source (kind, order_id, order_item_id),
  ADD KEY idx_bill_item_customer (customer_id, created_at),
  ADD KEY idx_bill_item_reversal (ref_reversal_of);
