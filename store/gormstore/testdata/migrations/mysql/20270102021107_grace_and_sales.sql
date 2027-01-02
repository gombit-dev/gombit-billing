-- Modify "billing_access" table
ALTER TABLE `billing_access` ADD COLUMN `grace_until` bigint NOT NULL DEFAULT 0;
-- Create "billing_sales_changes" table
CREATE TABLE `billing_sales_changes` (`id` varchar(32) CHARSET ascii NOT NULL COLLATE ascii_bin, `namespace` varchar(200) CHARSET ascii NOT NULL COLLATE ascii_bin, `revision` bigint NOT NULL, `suspended` bool NOT NULL, `actor` varchar(128) CHARSET ascii NOT NULL COLLATE ascii_bin, `changed_at` bigint NOT NULL, PRIMARY KEY (`id`), UNIQUE INDEX `idx_billing_sales_changes_revision` (`namespace`, `revision`)) CHARSET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
