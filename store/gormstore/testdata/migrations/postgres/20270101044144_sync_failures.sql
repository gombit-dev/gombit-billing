-- Modify "billing_subjects" table
ALTER TABLE "billing_subjects" ADD COLUMN "sync_failures" bigint NOT NULL DEFAULT 0, ADD COLUMN "sync_error" character varying(64) NOT NULL DEFAULT '';
