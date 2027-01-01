-- Create "billing_activations" table
CREATE TABLE "billing_activations" ("id" character varying(32) NOT NULL, "namespace" character varying(200) NOT NULL, "fingerprint" character varying(64) NOT NULL, "verified" boolean NOT NULL, "actor" character varying(128) NOT NULL, "checked_at" bigint NOT NULL, PRIMARY KEY ("id"));
-- Create index "idx_billing_activations_latest" to table: "billing_activations"
CREATE INDEX "idx_billing_activations_latest" ON "billing_activations" ("namespace", "fingerprint", "checked_at");
