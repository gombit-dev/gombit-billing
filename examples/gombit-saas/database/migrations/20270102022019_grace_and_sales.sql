-- Add column "grace_until" to table: "billing_access"
ALTER TABLE `billing_access` ADD COLUMN `grace_until` integer NOT NULL DEFAULT 0;
-- Create "billing_sales_changes" table
CREATE TABLE `billing_sales_changes` (
  `id` varchar NOT NULL,
  `namespace` varchar NOT NULL,
  `revision` integer NOT NULL,
  `suspended` numeric NOT NULL,
  `actor` varchar NOT NULL,
  `changed_at` integer NOT NULL,
  PRIMARY KEY (`id`)
);
-- Create index "idx_billing_sales_changes_revision" to table: "billing_sales_changes"
CREATE UNIQUE INDEX `idx_billing_sales_changes_revision` ON `billing_sales_changes` (`namespace`, `revision`);
