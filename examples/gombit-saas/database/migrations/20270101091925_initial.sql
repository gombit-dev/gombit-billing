-- Create "billing_offers" table
CREATE TABLE `billing_offers` (
  `id` varchar NOT NULL,
  `namespace` varchar NOT NULL,
  `offer_key` varchar NOT NULL,
  `price_id` varchar NOT NULL,
  `plan_key` varchar NOT NULL,
  `amount_minor` integer NOT NULL,
  `currency` varchar NOT NULL,
  `billing_interval` varchar NOT NULL,
  `archived` numeric NOT NULL,
  `created_at` integer NOT NULL,
  PRIMARY KEY (`id`)
);
-- Create index "idx_billing_offers_price" to table: "billing_offers"
CREATE UNIQUE INDEX `idx_billing_offers_price` ON `billing_offers` (`namespace`, `price_id`);
-- Create index "idx_billing_offers_offer" to table: "billing_offers"
CREATE UNIQUE INDEX `idx_billing_offers_offer` ON `billing_offers` (`namespace`, `offer_key`);
-- Create "projects" table
CREATE TABLE `projects` (
  `id` integer NULL PRIMARY KEY AUTOINCREMENT,
  `created_at` datetime NULL,
  `updated_at` datetime NULL,
  `owner_id` integer NOT NULL,
  `name` text NOT NULL
);
-- Create index "idx_projects_owner_id" to table: "projects"
CREATE INDEX `idx_projects_owner_id` ON `projects` (`owner_id`);
-- Create "project_usage" table
CREATE TABLE `project_usage` (
  `owner_id` integer NULL,
  `projects` integer NOT NULL,
  PRIMARY KEY (`owner_id`)
);
-- Create "billing_subjects" table
CREATE TABLE `billing_subjects` (
  `id` varchar NOT NULL,
  `namespace` varchar NOT NULL,
  `kind` varchar NOT NULL,
  `external_id` varchar NOT NULL,
  `lease_owner` varchar NOT NULL,
  `lease_epoch` integer NOT NULL,
  `lease_until` integer NOT NULL,
  `checkout_operation` varchar NOT NULL,
  `next_sync_at` integer NOT NULL,
  `sync_failures` integer NOT NULL DEFAULT 0,
  `sync_error` varchar NOT NULL DEFAULT '',
  `created_at` integer NOT NULL,
  `updated_at` integer NOT NULL,
  PRIMARY KEY (`id`)
);
-- Create index "idx_billing_subjects_due" to table: "billing_subjects"
CREATE INDEX `idx_billing_subjects_due` ON `billing_subjects` (`namespace`, `next_sync_at`);
-- Create index "idx_billing_subjects_ref" to table: "billing_subjects"
CREATE UNIQUE INDEX `idx_billing_subjects_ref` ON `billing_subjects` (`namespace`, `kind`, `external_id`);
-- Create index "idx_billing_subjects_scope" to table: "billing_subjects"
CREATE UNIQUE INDEX `idx_billing_subjects_scope` ON `billing_subjects` (`id`, `namespace`);
-- Create "billing_access" table
CREATE TABLE `billing_access` (
  `subject_id` varchar NOT NULL,
  `namespace` varchar NOT NULL,
  `plan_key` varchar NOT NULL,
  `offer_key` varchar NOT NULL,
  `subscription_id` varchar NOT NULL,
  `status` varchar NOT NULL,
  `reason` varchar NOT NULL,
  `quarantined` numeric NOT NULL,
  `canceling` numeric NOT NULL,
  `paid_through` integer NOT NULL,
  `valid_until` integer NOT NULL,
  `observed_at` integer NOT NULL,
  `generation` integer NOT NULL,
  `updated_at` integer NOT NULL,
  PRIMARY KEY (`subject_id`),
  CONSTRAINT `fk_billing_access_subject` FOREIGN KEY (`subject_id`, `namespace`) REFERENCES `billing_subjects` (`id`, `namespace`) ON UPDATE RESTRICT ON DELETE RESTRICT
);
-- Create "billing_activations" table
CREATE TABLE `billing_activations` (
  `id` varchar NOT NULL,
  `namespace` varchar NOT NULL,
  `fingerprint` varchar NOT NULL,
  `verified` numeric NOT NULL,
  `actor` varchar NOT NULL,
  `checked_at` integer NOT NULL,
  PRIMARY KEY (`id`)
);
-- Create index "idx_billing_activations_latest" to table: "billing_activations"
CREATE INDEX `idx_billing_activations_latest` ON `billing_activations` (`namespace`, `fingerprint`, `checked_at`);
-- Create "billing_audit" table
CREATE TABLE `billing_audit` (
  `id` varchar NOT NULL,
  `namespace` varchar NOT NULL,
  `subject_id` varchar NOT NULL,
  `actor` varchar NOT NULL,
  `before_state` varchar NOT NULL,
  `after_state` varchar NOT NULL,
  `correlation_id` varchar NOT NULL,
  `occurred_at` integer NOT NULL,
  PRIMARY KEY (`id`),
  CONSTRAINT `fk_billing_audit_subject` FOREIGN KEY (`subject_id`, `namespace`) REFERENCES `billing_subjects` (`id`, `namespace`) ON UPDATE RESTRICT ON DELETE RESTRICT
);
-- Create index "idx_billing_audit_subject" to table: "billing_audit"
CREATE INDEX `idx_billing_audit_subject` ON `billing_audit` (`subject_id`, `occurred_at`);
-- Create "billing_customers" table
CREATE TABLE `billing_customers` (
  `subject_id` varchar NOT NULL,
  `namespace` varchar NOT NULL,
  `customer_id` varchar NOT NULL,
  `created_at` integer NOT NULL,
  PRIMARY KEY (`subject_id`),
  CONSTRAINT `fk_billing_customers_subject` FOREIGN KEY (`subject_id`, `namespace`) REFERENCES `billing_subjects` (`id`, `namespace`) ON UPDATE RESTRICT ON DELETE RESTRICT
);
-- Create index "idx_billing_customers_customer" to table: "billing_customers"
CREATE UNIQUE INDEX `idx_billing_customers_customer` ON `billing_customers` (`namespace`, `customer_id`);
-- Create "billing_inbox" table
CREATE TABLE `billing_inbox` (
  `id` varchar NOT NULL,
  `namespace` varchar NOT NULL,
  `event_id` varchar NOT NULL,
  `type` varchar NOT NULL,
  `customer_id` varchar NOT NULL,
  `subscription_id` varchar NOT NULL,
  `checkout_id` varchar NOT NULL,
  `state` varchar NOT NULL,
  `lease_owner` varchar NOT NULL,
  `lease_epoch` integer NOT NULL,
  `lease_until` integer NOT NULL,
  `attempts` integer NOT NULL,
  `due_at` integer NOT NULL,
  `error_code` varchar NOT NULL,
  `received_at` integer NOT NULL,
  `completed_at` integer NOT NULL,
  PRIMARY KEY (`id`)
);
-- Create index "idx_billing_inbox_due" to table: "billing_inbox"
CREATE INDEX `idx_billing_inbox_due` ON `billing_inbox` (`namespace`, `due_at`);
-- Create index "idx_billing_inbox_event" to table: "billing_inbox"
CREATE UNIQUE INDEX `idx_billing_inbox_event` ON `billing_inbox` (`namespace`, `event_id`);
-- Create "billing_operations" table
CREATE TABLE `billing_operations` (
  `id` varchar NOT NULL,
  `namespace` varchar NOT NULL,
  `subject_id` varchar NOT NULL,
  `kind` varchar NOT NULL,
  `request_key` varchar NOT NULL,
  `offer_key` varchar NOT NULL,
  `price_id` varchar NOT NULL,
  `state` varchar NOT NULL,
  `customer_id` varchar NOT NULL,
  `checkout_id` varchar NOT NULL,
  `lease_owner` varchar NOT NULL,
  `lease_epoch` integer NOT NULL,
  `lease_until` integer NOT NULL,
  `attempts` integer NOT NULL,
  `first_attempt_at` integer NOT NULL,
  `due_at` integer NOT NULL,
  `error_code` varchar NOT NULL,
  `created_at` integer NOT NULL,
  `updated_at` integer NOT NULL,
  PRIMARY KEY (`id`),
  CONSTRAINT `fk_billing_operations_subject` FOREIGN KEY (`subject_id`, `namespace`) REFERENCES `billing_subjects` (`id`, `namespace`) ON UPDATE RESTRICT ON DELETE RESTRICT
);
-- Create index "idx_billing_operations_subject" to table: "billing_operations"
CREATE INDEX `idx_billing_operations_subject` ON `billing_operations` (`subject_id`);
-- Create index "idx_billing_operations_due" to table: "billing_operations"
CREATE INDEX `idx_billing_operations_due` ON `billing_operations` (`namespace`, `due_at`);
-- Create index "idx_billing_operations_request" to table: "billing_operations"
CREATE UNIQUE INDEX `idx_billing_operations_request` ON `billing_operations` (`namespace`, `subject_id`, `kind`, `request_key`);
-- Create "billing_subscriptions" table
CREATE TABLE `billing_subscriptions` (
  `id` varchar NOT NULL,
  `namespace` varchar NOT NULL,
  `subscription_id` varchar NOT NULL,
  `subject_id` varchar NOT NULL,
  `status` varchar NOT NULL,
  `price_id` varchar NOT NULL,
  `period_end` integer NOT NULL,
  `cancel_at_period_end` numeric NOT NULL,
  `cancel_at` integer NOT NULL,
  `observed_at` integer NOT NULL,
  `created_at` integer NOT NULL,
  `updated_at` integer NOT NULL,
  PRIMARY KEY (`id`),
  CONSTRAINT `fk_billing_subscriptions_subject` FOREIGN KEY (`subject_id`, `namespace`) REFERENCES `billing_subjects` (`id`, `namespace`) ON UPDATE RESTRICT ON DELETE RESTRICT
);
-- Create index "idx_billing_subscriptions_subject" to table: "billing_subscriptions"
CREATE INDEX `idx_billing_subscriptions_subject` ON `billing_subscriptions` (`subject_id`);
-- Create index "idx_billing_subscriptions_subscription" to table: "billing_subscriptions"
CREATE UNIQUE INDEX `idx_billing_subscriptions_subscription` ON `billing_subscriptions` (`namespace`, `subscription_id`);
-- Create "auth_audit_events" table
CREATE TABLE `auth_audit_events` (
  `id` integer NULL PRIMARY KEY AUTOINCREMENT,
  `occurred_at` datetime NOT NULL,
  `action` text NOT NULL,
  `actor_user_id` integer NULL,
  `target_user_id` integer NULL,
  `target_type` text NULL,
  `target_id` text NULL,
  `request_id` text NULL,
  `ip` text NULL,
  `user_agent` text NULL,
  `details` text NULL
);
-- Create index "idx_auth_audit_events_request_id" to table: "auth_audit_events"
CREATE INDEX `idx_auth_audit_events_request_id` ON `auth_audit_events` (`request_id`);
-- Create index "idx_auth_audit_events_target_user_id" to table: "auth_audit_events"
CREATE INDEX `idx_auth_audit_events_target_user_id` ON `auth_audit_events` (`target_user_id`);
-- Create index "idx_auth_audit_events_actor_user_id" to table: "auth_audit_events"
CREATE INDEX `idx_auth_audit_events_actor_user_id` ON `auth_audit_events` (`actor_user_id`);
-- Create index "idx_auth_audit_events_action" to table: "auth_audit_events"
CREATE INDEX `idx_auth_audit_events_action` ON `auth_audit_events` (`action`);
-- Create index "idx_auth_audit_events_occurred_at" to table: "auth_audit_events"
CREATE INDEX `idx_auth_audit_events_occurred_at` ON `auth_audit_events` (`occurred_at`);
-- Create "groups" table
CREATE TABLE `groups` (
  `id` integer NULL PRIMARY KEY AUTOINCREMENT,
  `name` text NOT NULL,
  `created_at` datetime NULL,
  `updated_at` datetime NULL
);
-- Create index "idx_groups_name" to table: "groups"
CREATE UNIQUE INDEX `idx_groups_name` ON `groups` (`name`);
-- Create "permissions" table
CREATE TABLE `permissions` (
  `id` integer NULL PRIMARY KEY AUTOINCREMENT,
  `permission_key` text NOT NULL,
  `description` text NULL,
  `created_at` datetime NULL,
  `updated_at` datetime NULL
);
-- Create index "idx_permissions_key" to table: "permissions"
CREATE UNIQUE INDEX `idx_permissions_key` ON `permissions` (`permission_key`);
-- Create "auth_group_permissions" table
CREATE TABLE `auth_group_permissions` (
  `group_id` integer NULL,
  `permission_id` integer NULL,
  PRIMARY KEY (`group_id`, `permission_id`),
  CONSTRAINT `fk_auth_group_permissions_permission` FOREIGN KEY (`permission_id`) REFERENCES `permissions` (`id`) ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT `fk_auth_group_permissions_group` FOREIGN KEY (`group_id`) REFERENCES `groups` (`id`) ON UPDATE NO ACTION ON DELETE NO ACTION
);
-- Create "auth_identity_links" table
CREATE TABLE `auth_identity_links` (
  `id` integer NULL PRIMARY KEY AUTOINCREMENT,
  `user_id` integer NOT NULL,
  `provider` text NOT NULL,
  `subject_key` text NOT NULL,
  `subject` text NOT NULL,
  `email` text NOT NULL DEFAULT '',
  `last_used_at` datetime NULL,
  `created_at` datetime NULL
);
-- Create index "idx_auth_identity_links_provider_subject" to table: "auth_identity_links"
CREATE UNIQUE INDEX `idx_auth_identity_links_provider_subject` ON `auth_identity_links` (`provider`, `subject_key`);
-- Create index "idx_auth_identity_links_user_id" to table: "auth_identity_links"
CREATE INDEX `idx_auth_identity_links_user_id` ON `auth_identity_links` (`user_id`);
-- Create "auth_one_time_tokens" table
CREATE TABLE `auth_one_time_tokens` (
  `id` integer NULL PRIMARY KEY AUTOINCREMENT,
  `user_id` integer NOT NULL,
  `purpose` text NOT NULL,
  `token_hash` text NOT NULL,
  `email` text NOT NULL,
  `from_email` text NOT NULL DEFAULT '',
  `expires_at` datetime NOT NULL,
  `sent_at` datetime NULL,
  `used_at` datetime NULL,
  `created_at` datetime NULL
);
-- Create index "idx_auth_one_time_tokens_expires_at" to table: "auth_one_time_tokens"
CREATE INDEX `idx_auth_one_time_tokens_expires_at` ON `auth_one_time_tokens` (`expires_at`);
-- Create index "idx_auth_one_time_tokens_token_hash" to table: "auth_one_time_tokens"
CREATE UNIQUE INDEX `idx_auth_one_time_tokens_token_hash` ON `auth_one_time_tokens` (`token_hash`);
-- Create index "idx_auth_one_time_tokens_user_purpose" to table: "auth_one_time_tokens"
CREATE INDEX `idx_auth_one_time_tokens_user_purpose` ON `auth_one_time_tokens` (`user_id`, `purpose`);
-- Create "auth_recovery_codes" table
CREATE TABLE `auth_recovery_codes` (
  `id` integer NULL PRIMARY KEY AUTOINCREMENT,
  `user_id` integer NOT NULL,
  `code_hash` text NOT NULL,
  `used_at` datetime NULL,
  `created_at` datetime NULL
);
-- Create index "idx_auth_recovery_codes_code_hash" to table: "auth_recovery_codes"
CREATE UNIQUE INDEX `idx_auth_recovery_codes_code_hash` ON `auth_recovery_codes` (`code_hash`);
-- Create index "idx_auth_recovery_codes_user_id" to table: "auth_recovery_codes"
CREATE INDEX `idx_auth_recovery_codes_user_id` ON `auth_recovery_codes` (`user_id`);
-- Create "refresh_tokens" table
CREATE TABLE `refresh_tokens` (
  `id` integer NULL PRIMARY KEY AUTOINCREMENT,
  `user_id` integer NOT NULL,
  `token_hash` text NOT NULL,
  `expires_at` datetime NOT NULL,
  `revoked_at` datetime NULL,
  `replaced_by` integer NULL,
  `session_id` text NULL,
  `user_agent` text NULL,
  `client_address` text NULL,
  `location` text NULL,
  `created_at` datetime NULL
);
-- Create index "idx_refresh_tokens_session_id" to table: "refresh_tokens"
CREATE INDEX `idx_refresh_tokens_session_id` ON `refresh_tokens` (`session_id`);
-- Create index "idx_refresh_tokens_revoked_at" to table: "refresh_tokens"
CREATE INDEX `idx_refresh_tokens_revoked_at` ON `refresh_tokens` (`revoked_at`);
-- Create index "idx_refresh_tokens_expires_at" to table: "refresh_tokens"
CREATE INDEX `idx_refresh_tokens_expires_at` ON `refresh_tokens` (`expires_at`);
-- Create index "idx_refresh_tokens_token_hash" to table: "refresh_tokens"
CREATE UNIQUE INDEX `idx_refresh_tokens_token_hash` ON `refresh_tokens` (`token_hash`);
-- Create index "idx_refresh_tokens_user_id" to table: "refresh_tokens"
CREATE INDEX `idx_refresh_tokens_user_id` ON `refresh_tokens` (`user_id`);
-- Create "auth_totp_factors" table
CREATE TABLE `auth_totp_factors` (
  `id` integer NULL PRIMARY KEY AUTOINCREMENT,
  `user_id` integer NOT NULL,
  `secret` text NOT NULL,
  `confirmed_at` datetime NULL,
  `last_step` integer NOT NULL DEFAULT 0,
  `created_at` datetime NULL,
  `updated_at` datetime NULL
);
-- Create index "idx_auth_totp_factors_user_id" to table: "auth_totp_factors"
CREATE UNIQUE INDEX `idx_auth_totp_factors_user_id` ON `auth_totp_factors` (`user_id`);
-- Create "users" table
CREATE TABLE `users` (
  `id` integer NULL PRIMARY KEY AUTOINCREMENT,
  `email` text NOT NULL,
  `password_hash` text NOT NULL,
  `is_superuser` numeric NOT NULL DEFAULT false,
  `disabled_at` datetime NULL,
  `email_verified_at` datetime NULL,
  `verified_email` text NOT NULL DEFAULT '',
  `created_at` datetime NULL,
  `updated_at` datetime NULL
);
-- Create index "idx_users_email" to table: "users"
CREATE UNIQUE INDEX `idx_users_email` ON `users` (`email`);
-- Create "auth_user_permissions" table
CREATE TABLE `auth_user_permissions` (
  `user_id` integer NULL,
  `permission_id` integer NULL,
  PRIMARY KEY (`user_id`, `permission_id`),
  CONSTRAINT `fk_auth_user_permissions_permission` FOREIGN KEY (`permission_id`) REFERENCES `permissions` (`id`) ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT `fk_auth_user_permissions_user` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON UPDATE NO ACTION ON DELETE NO ACTION
);
-- Create "auth_user_groups" table
CREATE TABLE `auth_user_groups` (
  `user_id` integer NULL,
  `group_id` integer NULL,
  PRIMARY KEY (`user_id`, `group_id`),
  CONSTRAINT `fk_auth_user_groups_group` FOREIGN KEY (`group_id`) REFERENCES `groups` (`id`) ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT `fk_auth_user_groups_user` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON UPDATE NO ACTION ON DELETE NO ACTION
);
-- Create "storage_claims" table
CREATE TABLE `storage_claims` (
  `object_key` text NULL,
  `state` text NOT NULL,
  `created_at` datetime NULL,
  `lease_until` datetime NULL,
  `staged` numeric NOT NULL DEFAULT false,
  `scope` text NOT NULL DEFAULT '',
  `publication` text NULL,
  `updated_at` datetime NULL,
  PRIMARY KEY (`object_key`)
);
-- Create index "idx_storage_claims_sweep" to table: "storage_claims"
CREATE INDEX `idx_storage_claims_sweep` ON `storage_claims` (`state`, `created_at`);
