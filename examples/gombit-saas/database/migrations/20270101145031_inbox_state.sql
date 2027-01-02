-- Create index "idx_billing_inbox_state" to table: "billing_inbox"
CREATE INDEX `idx_billing_inbox_state` ON `billing_inbox` (`namespace`, `state`);
