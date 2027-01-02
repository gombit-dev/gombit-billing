-- Create "billing_inbox" table
CREATE TABLE "billing_inbox" ("id" character varying(32) NOT NULL, "namespace" character varying(200) NOT NULL, "event_id" character varying(255) NOT NULL, "type" character varying(100) NOT NULL, "customer_id" character varying(255) NOT NULL, "subscription_id" character varying(255) NOT NULL, "checkout_id" character varying(255) NOT NULL, "state" character varying(16) NOT NULL, "lease_owner" character varying(64) NOT NULL, "lease_epoch" bigint NOT NULL, "lease_until" bigint NOT NULL, "attempts" bigint NOT NULL, "due_at" bigint NOT NULL, "error_code" character varying(64) NOT NULL, "received_at" bigint NOT NULL, "completed_at" bigint NOT NULL, PRIMARY KEY ("id"));
-- Create index "idx_billing_inbox_due" to table: "billing_inbox"
CREATE INDEX "idx_billing_inbox_due" ON "billing_inbox" ("namespace", "due_at");
-- Create index "idx_billing_inbox_event" to table: "billing_inbox"
CREATE UNIQUE INDEX "idx_billing_inbox_event" ON "billing_inbox" ("namespace", "event_id");
-- Create "billing_offers" table
CREATE TABLE "billing_offers" ("id" character varying(32) NOT NULL, "namespace" character varying(200) NOT NULL, "offer_key" character varying(64) NOT NULL, "price_id" character varying(255) NOT NULL, "plan_key" character varying(64) NOT NULL, "amount_minor" bigint NOT NULL, "currency" character varying(3) NOT NULL, "billing_interval" character varying(16) NOT NULL, "archived" boolean NOT NULL, "created_at" bigint NOT NULL, PRIMARY KEY ("id"));
-- Create index "idx_billing_offers_offer" to table: "billing_offers"
CREATE UNIQUE INDEX "idx_billing_offers_offer" ON "billing_offers" ("namespace", "offer_key");
-- Create index "idx_billing_offers_price" to table: "billing_offers"
CREATE UNIQUE INDEX "idx_billing_offers_price" ON "billing_offers" ("namespace", "price_id");
-- Create "billing_subjects" table
CREATE TABLE "billing_subjects" ("id" character varying(32) NOT NULL, "namespace" character varying(200) NOT NULL, "kind" character varying(64) NOT NULL, "external_id" character varying(128) NOT NULL, "lease_owner" character varying(64) NOT NULL, "lease_epoch" bigint NOT NULL, "lease_until" bigint NOT NULL, "checkout_operation" character varying(64) NOT NULL, "next_sync_at" bigint NOT NULL, "created_at" bigint NOT NULL, "updated_at" bigint NOT NULL, PRIMARY KEY ("id"));
-- Create index "idx_billing_subjects_due" to table: "billing_subjects"
CREATE INDEX "idx_billing_subjects_due" ON "billing_subjects" ("namespace", "next_sync_at");
-- Create index "idx_billing_subjects_ref" to table: "billing_subjects"
CREATE UNIQUE INDEX "idx_billing_subjects_ref" ON "billing_subjects" ("namespace", "kind", "external_id");
-- Create index "idx_billing_subjects_scope" to table: "billing_subjects"
CREATE UNIQUE INDEX "idx_billing_subjects_scope" ON "billing_subjects" ("id", "namespace");
-- Create "billing_access" table
CREATE TABLE "billing_access" ("subject_id" character varying(32) NOT NULL, "namespace" character varying(200) NOT NULL, "plan_key" character varying(64) NOT NULL, "offer_key" character varying(64) NOT NULL, "subscription_id" character varying(255) NOT NULL, "status" character varying(32) NOT NULL, "reason" character varying(64) NOT NULL, "quarantined" boolean NOT NULL, "canceling" boolean NOT NULL, "paid_through" bigint NOT NULL, "valid_until" bigint NOT NULL, "observed_at" bigint NOT NULL, "generation" bigint NOT NULL, "updated_at" bigint NOT NULL, PRIMARY KEY ("subject_id"), CONSTRAINT "fk_billing_access_subject" FOREIGN KEY ("subject_id", "namespace") REFERENCES "billing_subjects" ("id", "namespace") ON UPDATE RESTRICT ON DELETE RESTRICT);
-- Create "billing_audit" table
CREATE TABLE "billing_audit" ("id" character varying(32) NOT NULL, "namespace" character varying(200) NOT NULL, "subject_id" character varying(32) NOT NULL, "actor" character varying(128) NOT NULL, "before_state" character varying(255) NOT NULL, "after_state" character varying(255) NOT NULL, "correlation_id" character varying(255) NOT NULL, "occurred_at" bigint NOT NULL, PRIMARY KEY ("id"), CONSTRAINT "fk_billing_audit_subject" FOREIGN KEY ("subject_id", "namespace") REFERENCES "billing_subjects" ("id", "namespace") ON UPDATE RESTRICT ON DELETE RESTRICT);
-- Create index "idx_billing_audit_subject" to table: "billing_audit"
CREATE INDEX "idx_billing_audit_subject" ON "billing_audit" ("subject_id", "occurred_at");
-- Create "billing_customers" table
CREATE TABLE "billing_customers" ("subject_id" character varying(32) NOT NULL, "namespace" character varying(200) NOT NULL, "customer_id" character varying(255) NOT NULL, "created_at" bigint NOT NULL, PRIMARY KEY ("subject_id"), CONSTRAINT "fk_billing_customers_subject" FOREIGN KEY ("subject_id", "namespace") REFERENCES "billing_subjects" ("id", "namespace") ON UPDATE RESTRICT ON DELETE RESTRICT);
-- Create index "idx_billing_customers_customer" to table: "billing_customers"
CREATE UNIQUE INDEX "idx_billing_customers_customer" ON "billing_customers" ("namespace", "customer_id");
-- Create "billing_operations" table
CREATE TABLE "billing_operations" ("id" character varying(64) NOT NULL, "namespace" character varying(200) NOT NULL, "subject_id" character varying(32) NOT NULL, "kind" character varying(16) NOT NULL, "request_key" character varying(128) NOT NULL, "offer_key" character varying(64) NOT NULL, "price_id" character varying(255) NOT NULL, "state" character varying(16) NOT NULL, "customer_id" character varying(255) NOT NULL, "checkout_id" character varying(255) NOT NULL, "lease_owner" character varying(64) NOT NULL, "lease_epoch" bigint NOT NULL, "lease_until" bigint NOT NULL, "attempts" bigint NOT NULL, "first_attempt_at" bigint NOT NULL, "due_at" bigint NOT NULL, "error_code" character varying(64) NOT NULL, "created_at" bigint NOT NULL, "updated_at" bigint NOT NULL, PRIMARY KEY ("id"), CONSTRAINT "fk_billing_operations_subject" FOREIGN KEY ("subject_id", "namespace") REFERENCES "billing_subjects" ("id", "namespace") ON UPDATE RESTRICT ON DELETE RESTRICT);
-- Create index "idx_billing_operations_due" to table: "billing_operations"
CREATE INDEX "idx_billing_operations_due" ON "billing_operations" ("namespace", "due_at");
-- Create index "idx_billing_operations_request" to table: "billing_operations"
CREATE UNIQUE INDEX "idx_billing_operations_request" ON "billing_operations" ("namespace", "subject_id", "kind", "request_key");
-- Create index "idx_billing_operations_subject" to table: "billing_operations"
CREATE INDEX "idx_billing_operations_subject" ON "billing_operations" ("subject_id");
-- Create "billing_subscriptions" table
CREATE TABLE "billing_subscriptions" ("id" character varying(32) NOT NULL, "namespace" character varying(200) NOT NULL, "subscription_id" character varying(255) NOT NULL, "subject_id" character varying(32) NOT NULL, "status" character varying(32) NOT NULL, "price_id" character varying(255) NOT NULL, "period_end" bigint NOT NULL, "cancel_at_period_end" boolean NOT NULL, "cancel_at" bigint NOT NULL, "observed_at" bigint NOT NULL, "created_at" bigint NOT NULL, "updated_at" bigint NOT NULL, PRIMARY KEY ("id"), CONSTRAINT "fk_billing_subscriptions_subject" FOREIGN KEY ("subject_id", "namespace") REFERENCES "billing_subjects" ("id", "namespace") ON UPDATE RESTRICT ON DELETE RESTRICT);
-- Create index "idx_billing_subscriptions_subject" to table: "billing_subscriptions"
CREATE INDEX "idx_billing_subscriptions_subject" ON "billing_subscriptions" ("subject_id");
-- Create index "idx_billing_subscriptions_subscription" to table: "billing_subscriptions"
CREATE UNIQUE INDEX "idx_billing_subscriptions_subscription" ON "billing_subscriptions" ("namespace", "subscription_id");
