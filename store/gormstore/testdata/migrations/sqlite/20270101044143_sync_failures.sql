-- Add column "sync_failures" to table: "billing_subjects"
ALTER TABLE `billing_subjects` ADD COLUMN `sync_failures` integer NOT NULL DEFAULT 0;
-- Add column "sync_error" to table: "billing_subjects"
ALTER TABLE `billing_subjects` ADD COLUMN `sync_error` varchar NOT NULL DEFAULT '';
