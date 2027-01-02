-- Create "billing_activations" table
CREATE TABLE `billing_activations` (`id` varchar NOT NULL, `namespace` varchar NOT NULL, `fingerprint` varchar NOT NULL, `verified` numeric NOT NULL, `actor` varchar NOT NULL, `checked_at` integer NOT NULL, PRIMARY KEY (`id`));
-- Create index "idx_billing_activations_latest" to table: "billing_activations"
CREATE INDEX `idx_billing_activations_latest` ON `billing_activations` (`namespace`, `fingerprint`, `checked_at`);
