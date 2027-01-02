-- Modify "billing_inbox" table
ALTER TABLE `billing_inbox` ADD INDEX `idx_billing_inbox_state` (`namespace`, `state`);
