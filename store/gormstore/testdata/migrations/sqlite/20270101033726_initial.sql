-- Create "billing_subjects" table
CREATE TABLE `billing_subjects` (`id` varchar NOT NULL, `namespace` varchar NOT NULL, `kind` varchar NOT NULL, `external_id` varchar NOT NULL, `lease_owner` varchar NOT NULL, `lease_epoch` integer NOT NULL, `lease_until` integer NOT NULL, `checkout_operation` varchar NOT NULL, `next_sync_at` integer NOT NULL, `created_at` integer NOT NULL, `updated_at` integer NOT NULL, PRIMARY KEY (`id`));
-- Create index "idx_billing_subjects_due" to table: "billing_subjects"
CREATE INDEX `idx_billing_subjects_due` ON `billing_subjects` (`namespace`, `next_sync_at`);
-- Create index "idx_billing_subjects_ref" to table: "billing_subjects"
CREATE UNIQUE INDEX `idx_billing_subjects_ref` ON `billing_subjects` (`namespace`, `kind`, `external_id`);
-- Create index "idx_billing_subjects_scope" to table: "billing_subjects"
CREATE UNIQUE INDEX `idx_billing_subjects_scope` ON `billing_subjects` (`id`, `namespace`);
-- Create "billing_customers" table
CREATE TABLE `billing_customers` (`subject_id` varchar NOT NULL, `namespace` varchar NOT NULL, `customer_id` varchar NOT NULL, `created_at` integer NOT NULL, PRIMARY KEY (`subject_id`), CONSTRAINT `fk_billing_customers_subject` FOREIGN KEY (`subject_id`, `namespace`) REFERENCES `billing_subjects` (`id`, `namespace`) ON UPDATE RESTRICT ON DELETE RESTRICT);
-- Create index "idx_billing_customers_customer" to table: "billing_customers"
CREATE UNIQUE INDEX `idx_billing_customers_customer` ON `billing_customers` (`namespace`, `customer_id`);
-- Create "billing_offers" table
CREATE TABLE `billing_offers` (`id` varchar NOT NULL, `namespace` varchar NOT NULL, `offer_key` varchar NOT NULL, `price_id` varchar NOT NULL, `plan_key` varchar NOT NULL, `amount_minor` integer NOT NULL, `currency` varchar NOT NULL, `billing_interval` varchar NOT NULL, `archived` numeric NOT NULL, `created_at` integer NOT NULL, PRIMARY KEY (`id`));
-- Create index "idx_billing_offers_price" to table: "billing_offers"
CREATE UNIQUE INDEX `idx_billing_offers_price` ON `billing_offers` (`namespace`, `price_id`);
-- Create index "idx_billing_offers_offer" to table: "billing_offers"
CREATE UNIQUE INDEX `idx_billing_offers_offer` ON `billing_offers` (`namespace`, `offer_key`);
-- Create "billing_subscriptions" table
CREATE TABLE `billing_subscriptions` (`id` varchar NOT NULL, `namespace` varchar NOT NULL, `subscription_id` varchar NOT NULL, `subject_id` varchar NOT NULL, `status` varchar NOT NULL, `price_id` varchar NOT NULL, `period_end` integer NOT NULL, `cancel_at_period_end` numeric NOT NULL, `cancel_at` integer NOT NULL, `observed_at` integer NOT NULL, `created_at` integer NOT NULL, `updated_at` integer NOT NULL, PRIMARY KEY (`id`), CONSTRAINT `fk_billing_subscriptions_subject` FOREIGN KEY (`subject_id`, `namespace`) REFERENCES `billing_subjects` (`id`, `namespace`) ON UPDATE RESTRICT ON DELETE RESTRICT);
-- Create index "idx_billing_subscriptions_subject" to table: "billing_subscriptions"
CREATE INDEX `idx_billing_subscriptions_subject` ON `billing_subscriptions` (`subject_id`);
-- Create index "idx_billing_subscriptions_subscription" to table: "billing_subscriptions"
CREATE UNIQUE INDEX `idx_billing_subscriptions_subscription` ON `billing_subscriptions` (`namespace`, `subscription_id`);
-- Create "billing_access" table
CREATE TABLE `billing_access` (`subject_id` varchar NOT NULL, `namespace` varchar NOT NULL, `plan_key` varchar NOT NULL, `offer_key` varchar NOT NULL, `subscription_id` varchar NOT NULL, `status` varchar NOT NULL, `reason` varchar NOT NULL, `quarantined` numeric NOT NULL, `canceling` numeric NOT NULL, `paid_through` integer NOT NULL, `valid_until` integer NOT NULL, `observed_at` integer NOT NULL, `generation` integer NOT NULL, `updated_at` integer NOT NULL, PRIMARY KEY (`subject_id`), CONSTRAINT `fk_billing_access_subject` FOREIGN KEY (`subject_id`, `namespace`) REFERENCES `billing_subjects` (`id`, `namespace`) ON UPDATE RESTRICT ON DELETE RESTRICT);
-- Create "billing_operations" table
CREATE TABLE `billing_operations` (`id` varchar NOT NULL, `namespace` varchar NOT NULL, `subject_id` varchar NOT NULL, `kind` varchar NOT NULL, `request_key` varchar NOT NULL, `offer_key` varchar NOT NULL, `price_id` varchar NOT NULL, `state` varchar NOT NULL, `customer_id` varchar NOT NULL, `checkout_id` varchar NOT NULL, `lease_owner` varchar NOT NULL, `lease_epoch` integer NOT NULL, `lease_until` integer NOT NULL, `attempts` integer NOT NULL, `first_attempt_at` integer NOT NULL, `due_at` integer NOT NULL, `error_code` varchar NOT NULL, `created_at` integer NOT NULL, `updated_at` integer NOT NULL, PRIMARY KEY (`id`), CONSTRAINT `fk_billing_operations_subject` FOREIGN KEY (`subject_id`, `namespace`) REFERENCES `billing_subjects` (`id`, `namespace`) ON UPDATE RESTRICT ON DELETE RESTRICT);
-- Create index "idx_billing_operations_subject" to table: "billing_operations"
CREATE INDEX `idx_billing_operations_subject` ON `billing_operations` (`subject_id`);
-- Create index "idx_billing_operations_due" to table: "billing_operations"
CREATE INDEX `idx_billing_operations_due` ON `billing_operations` (`namespace`, `due_at`);
-- Create index "idx_billing_operations_request" to table: "billing_operations"
CREATE UNIQUE INDEX `idx_billing_operations_request` ON `billing_operations` (`namespace`, `subject_id`, `kind`, `request_key`);
-- Create "billing_inbox" table
CREATE TABLE `billing_inbox` (`id` varchar NOT NULL, `namespace` varchar NOT NULL, `event_id` varchar NOT NULL, `type` varchar NOT NULL, `customer_id` varchar NOT NULL, `subscription_id` varchar NOT NULL, `checkout_id` varchar NOT NULL, `state` varchar NOT NULL, `lease_owner` varchar NOT NULL, `lease_epoch` integer NOT NULL, `lease_until` integer NOT NULL, `attempts` integer NOT NULL, `due_at` integer NOT NULL, `error_code` varchar NOT NULL, `received_at` integer NOT NULL, `completed_at` integer NOT NULL, PRIMARY KEY (`id`));
-- Create index "idx_billing_inbox_due" to table: "billing_inbox"
CREATE INDEX `idx_billing_inbox_due` ON `billing_inbox` (`namespace`, `due_at`);
-- Create index "idx_billing_inbox_event" to table: "billing_inbox"
CREATE UNIQUE INDEX `idx_billing_inbox_event` ON `billing_inbox` (`namespace`, `event_id`);
-- Create "billing_audit" table
CREATE TABLE `billing_audit` (`id` varchar NOT NULL, `namespace` varchar NOT NULL, `subject_id` varchar NOT NULL, `actor` varchar NOT NULL, `before_state` varchar NOT NULL, `after_state` varchar NOT NULL, `correlation_id` varchar NOT NULL, `occurred_at` integer NOT NULL, PRIMARY KEY (`id`), CONSTRAINT `fk_billing_audit_subject` FOREIGN KEY (`subject_id`, `namespace`) REFERENCES `billing_subjects` (`id`, `namespace`) ON UPDATE RESTRICT ON DELETE RESTRICT);
-- Create index "idx_billing_audit_subject" to table: "billing_audit"
CREATE INDEX `idx_billing_audit_subject` ON `billing_audit` (`subject_id`, `occurred_at`);
