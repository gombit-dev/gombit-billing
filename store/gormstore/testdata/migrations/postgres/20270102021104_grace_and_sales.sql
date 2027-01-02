-- Modify "billing_access" table
ALTER TABLE "billing_access" ADD COLUMN "grace_until" bigint NOT NULL DEFAULT 0;
-- Create "billing_sales_changes" table
CREATE TABLE "billing_sales_changes" ("id" character varying(32) NOT NULL, "namespace" character varying(200) NOT NULL, "revision" bigint NOT NULL, "suspended" boolean NOT NULL, "actor" character varying(128) NOT NULL, "changed_at" bigint NOT NULL, PRIMARY KEY ("id"));
-- Create index "idx_billing_sales_changes_revision" to table: "billing_sales_changes"
CREATE UNIQUE INDEX "idx_billing_sales_changes_revision" ON "billing_sales_changes" ("namespace", "revision");
