package aceite

// RealSQLiteSchemaCase defines one of the 30 original real-world SQLite schemas
// representing Drizzle, Prisma, Django, Rails/ActiveRecord, GORM, and hand-written SQL.
type RealSQLiteSchemaCase struct {
	Name   string
	Origin string
	DDLs   []string
}

func RealSQLiteSchemas30() []RealSQLiteSchemaCase {
	return []RealSQLiteSchemaCase{
		// 1-5: Drizzle ORM style
		{
			Name:   "01_drizzle_users_sessions",
			Origin: "Drizzle",
			DDLs: []string{
				`CREATE TABLE "users" ("id" integer PRIMARY KEY AUTOINCREMENT NOT NULL, "email" text NOT NULL UNIQUE, "name" text NOT NULL, "role" text DEFAULT 'member' NOT NULL, "created_at" integer DEFAULT (unixepoch()) NOT NULL)`,
				`CREATE TABLE "sessions" ("id" text PRIMARY KEY NOT NULL, "user_id" integer NOT NULL, "expires_at" integer NOT NULL, FOREIGN KEY ("user_id") REFERENCES "users"("id") ON UPDATE NO ACTION ON DELETE CASCADE)`,
				`CREATE UNIQUE INDEX "users_email_lower_idx" ON "users" (lower("email"))`,
				`CREATE INDEX "sessions_user_exp_idx" ON "sessions" ("user_id", "expires_at" DESC)`,
			},
		},
		{
			Name:   "02_drizzle_saas_orgs_members",
			Origin: "Drizzle",
			DDLs: []string{
				`CREATE TABLE "organizations" ("id" text PRIMARY KEY NOT NULL, "slug" text NOT NULL, "name" text NOT NULL, "plan" text DEFAULT 'free' NOT NULL CHECK ("plan" IN ('free', 'pro', 'enterprise')))`,
				`CREATE UNIQUE INDEX "orgs_slug_uq" ON "organizations" ("slug" COLLATE NOCASE)`,
				`CREATE TABLE "memberships" ("org_id" text NOT NULL, "user_email" text NOT NULL COLLATE NOCASE, "role" text NOT NULL DEFAULT 'viewer', PRIMARY KEY ("org_id", "user_email"), CONSTRAINT "fk_memberships_org" FOREIGN KEY ("org_id") REFERENCES "organizations"("id") ON DELETE CASCADE ON UPDATE CASCADE)`,
			},
		},
		{
			Name:   "03_drizzle_blog_posts_tags",
			Origin: "Drizzle",
			DDLs: []string{
				`CREATE TABLE "posts" ("id" integer PRIMARY KEY AUTOINCREMENT, "slug" text NOT NULL, "title" text NOT NULL, "body" text NOT NULL DEFAULT '', "published" integer NOT NULL DEFAULT 0 CHECK ("published" IN (0, 1)), "published_at" text)`,
				`CREATE UNIQUE INDEX "posts_slug_idx" ON "posts" ("slug")`,
				`CREATE INDEX "posts_published_idx" ON "posts" ("published_at" DESC) WHERE "published" = 1`,
				`CREATE TABLE "tags" ("id" integer PRIMARY KEY AUTOINCREMENT, "name" text NOT NULL UNIQUE COLLATE NOCASE)`,
				`CREATE TABLE "post_tags" ("post_id" integer NOT NULL, "tag_id" integer NOT NULL, PRIMARY KEY ("post_id", "tag_id"), FOREIGN KEY ("post_id") REFERENCES "posts"("id") ON DELETE CASCADE, FOREIGN KEY ("tag_id") REFERENCES "tags"("id") ON DELETE CASCADE)`,
			},
		},
		{
			Name:   "04_drizzle_feature_flags",
			Origin: "Drizzle",
			DDLs: []string{
				`CREATE TABLE "feature_flags" ("key" text PRIMARY KEY NOT NULL, "enabled" integer NOT NULL DEFAULT (0), "rollout_pct" integer NOT NULL DEFAULT (0) CHECK ("rollout_pct" >= 0 AND "rollout_pct" <= 100), "rules_json" json DEFAULT '{}' NOT NULL, "updated_at" text DEFAULT CURRENT_TIMESTAMP NOT NULL)`,
				`CREATE INDEX "ff_enabled_partial" ON "feature_flags" ("key") WHERE "enabled" = 1`,
			},
		},
		{
			Name:   "05_drizzle_api_keys_audit",
			Origin: "Drizzle",
			DDLs: []string{
				`CREATE TABLE "api_keys" ("id" text PRIMARY KEY NOT NULL, "prefix" text NOT NULL, "secret_hash" blob NOT NULL, "scopes" text NOT NULL DEFAULT 'read', "revoked_at" text, "created_at" text NOT NULL DEFAULT (datetime('now')), CONSTRAINT "uq_api_keys_prefix" UNIQUE ("prefix"))`,
				`CREATE INDEX "api_keys_active_idx" ON "api_keys" ("prefix") WHERE "revoked_at" IS NULL`,
			},
		},
		// 6-10: Prisma ORM style
		{
			Name:   "06_prisma_ecommerce_orders",
			Origin: "Prisma",
			DDLs: []string{
				`CREATE TABLE "Customer" ("id" INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT, "email" TEXT NOT NULL, "fullName" TEXT NOT NULL, "createdAt" DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
				`CREATE UNIQUE INDEX "Customer_email_key" ON "Customer"("email")`,
				`CREATE TABLE "Order" ("id" INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT, "customerId" INTEGER NOT NULL, "status" TEXT NOT NULL DEFAULT 'PENDING', "totalCents" INTEGER NOT NULL DEFAULT 0 CHECK ("totalCents" >= 0), "createdAt" DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, CONSTRAINT "Order_customerId_fkey" FOREIGN KEY ("customerId") REFERENCES "Customer" ("id") ON DELETE RESTRICT ON UPDATE CASCADE)`,
				`CREATE INDEX "Order_customerId_createdAt_idx" ON "Order"("customerId", "createdAt" DESC)`,
			},
		},
		{
			Name:   "07_prisma_inventory_skus",
			Origin: "Prisma",
			DDLs: []string{
				`CREATE TABLE "Product" ("id" TEXT NOT NULL PRIMARY KEY, "sku" TEXT NOT NULL, "name" TEXT NOT NULL, "priceCents" INTEGER NOT NULL, "taxCents" INTEGER GENERATED ALWAYS AS ("priceCents" / 10) VIRTUAL, "grossCents" INTEGER GENERATED ALWAYS AS ("priceCents" + ("priceCents" / 10)) STORED, CONSTRAINT "Product_price_ck" CHECK ("priceCents" >= 0))`,
				`CREATE UNIQUE INDEX "Product_sku_key" ON "Product"("sku")`,
			},
		},
		{
			Name:   "08_prisma_support_tickets",
			Origin: "Prisma",
			DDLs: []string{
				`CREATE TABLE "Agent" ("id" INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT, "name" TEXT NOT NULL, "email" TEXT NOT NULL UNIQUE)`,
				`CREATE TABLE "Ticket" ("id" INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT, "subject" TEXT NOT NULL, "assigneeId" INTEGER, "priority" INTEGER NOT NULL DEFAULT 2 CHECK ("priority" BETWEEN 1 AND 5), "closed" INTEGER NOT NULL DEFAULT 0, CONSTRAINT "Ticket_assigneeId_fkey" FOREIGN KEY ("assigneeId") REFERENCES "Agent" ("id") ON DELETE SET NULL ON UPDATE CASCADE)`,
				`CREATE INDEX "Ticket_open_priority_idx" ON "Ticket"("priority" ASC, "id" DESC) WHERE "closed" = 0`,
			},
		},
		{
			Name:   "09_prisma_course_enrollment",
			Origin: "Prisma",
			DDLs: []string{
				`CREATE TABLE "Student" ("id" INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT, "email" TEXT NOT NULL UNIQUE)`,
				`CREATE TABLE "Course" ("id" INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT, "code" TEXT NOT NULL UNIQUE, "title" TEXT NOT NULL)`,
				`CREATE TABLE "Enrollment" ("studentId" INTEGER NOT NULL, "courseId" INTEGER NOT NULL, "grade" REAL, PRIMARY KEY ("studentId", "courseId"), CONSTRAINT "Enrollment_student_fkey" FOREIGN KEY ("studentId") REFERENCES "Student" ("id") ON DELETE CASCADE, CONSTRAINT "Enrollment_course_fkey" FOREIGN KEY ("courseId") REFERENCES "Course" ("id") ON DELETE CASCADE)`,
			},
		},
		{
			Name:   "10_prisma_comments_self_ref",
			Origin: "Prisma",
			DDLs: []string{
				`CREATE TABLE "Comment" ("id" INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT, "parentId" INTEGER, "author" TEXT NOT NULL, "body" TEXT NOT NULL, "createdAt" DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, CONSTRAINT "Comment_parentId_fkey" FOREIGN KEY ("parentId") REFERENCES "Comment" ("id") ON DELETE SET NULL ON UPDATE NO ACTION)`,
				`CREATE INDEX "Comment_parentId_idx" ON "Comment"("parentId") WHERE "parentId" IS NOT NULL`,
			},
		},
		// 11-15: Django ORM style
		{
			Name:   "11_django_auth_user_group",
			Origin: "Django",
			DDLs: []string{
				`CREATE TABLE "auth_group" ("id" integer NOT NULL PRIMARY KEY AUTOINCREMENT, "name" varchar(150) NOT NULL UNIQUE)`,
				`CREATE TABLE "auth_user" ("id" integer NOT NULL PRIMARY KEY AUTOINCREMENT, "password" varchar(128) NOT NULL, "last_login" datetime NULL, "is_superuser" bool NOT NULL, "username" varchar(150) NOT NULL UNIQUE, "email" varchar(254) NOT NULL, "is_active" bool NOT NULL DEFAULT 1, "date_joined" datetime NOT NULL)`,
				`CREATE TABLE "auth_user_groups" ("id" integer NOT NULL PRIMARY KEY AUTOINCREMENT, "user_id" integer NOT NULL REFERENCES "auth_user" ("id"), "group_id" integer NOT NULL REFERENCES "auth_group" ("id"))`,
				`CREATE UNIQUE INDEX "auth_user_groups_user_id_group_id_uniq" ON "auth_user_groups" ("user_id", "group_id")`,
				`CREATE INDEX "auth_user_groups_group_id_idx" ON "auth_user_groups" ("group_id")`,
			},
		},
		{
			Name:   "12_django_cms_pages",
			Origin: "Django",
			DDLs: []string{
				`CREATE TABLE "cms_site" ("id" integer NOT NULL PRIMARY KEY AUTOINCREMENT, "domain" varchar(100) NOT NULL UNIQUE COLLATE NOCASE, "name" varchar(50) NOT NULL)`,
				`CREATE TABLE "cms_page" ("id" integer NOT NULL PRIMARY KEY AUTOINCREMENT, "site_id" integer NOT NULL REFERENCES "cms_site" ("id") ON DELETE CASCADE, "path" varchar(255) NOT NULL, "title" varchar(255) NOT NULL, "is_live" bool NOT NULL DEFAULT 0, UNIQUE ("site_id", "path"))`,
				`CREATE INDEX "cms_page_live_idx" ON "cms_page" ("site_id", "path") WHERE "is_live" = 1`,
			},
		},
		{
			Name:   "13_django_polls_choices",
			Origin: "Django",
			DDLs: []string{
				`CREATE TABLE "polls_question" ("id" integer NOT NULL PRIMARY KEY AUTOINCREMENT, "question_text" varchar(200) NOT NULL, "pub_date" datetime NOT NULL)`,
				`CREATE TABLE "polls_choice" ("id" integer NOT NULL PRIMARY KEY AUTOINCREMENT, "choice_text" varchar(200) NOT NULL, "votes" integer NOT NULL DEFAULT 0 CHECK ("votes" >= 0), "question_id" integer NOT NULL REFERENCES "polls_question" ("id") ON DELETE CASCADE)`,
				`CREATE INDEX "polls_choice_question_id_idx" ON "polls_choice" ("question_id")`,
			},
		},
		{
			Name:   "14_django_billing_invoices",
			Origin: "Django",
			DDLs: []string{
				`CREATE TABLE "billing_invoice" ("id" integer NOT NULL PRIMARY KEY AUTOINCREMENT, "number" varchar(64) NOT NULL UNIQUE, "currency" char(3) NOT NULL DEFAULT 'BRL', "subtotal" numeric(12, 2) NOT NULL DEFAULT 0, "discount" numeric(12, 2) NOT NULL DEFAULT 0, "status" varchar(20) NOT NULL DEFAULT 'draft', CONSTRAINT "ck_invoice_nonneg" CHECK ("subtotal" >= 0 AND "discount" >= 0 AND "discount" <= "subtotal"))`,
				`CREATE INDEX "billing_invoice_status_idx" ON "billing_invoice" ("status", "id" DESC)`,
			},
		},
		{
			Name:   "15_django_webhooks_deliveries",
			Origin: "Django",
			DDLs: []string{
				`CREATE TABLE "webhooks_endpoint" ("id" integer NOT NULL PRIMARY KEY AUTOINCREMENT, "url" varchar(500) NOT NULL, "secret" varchar(128) NOT NULL, "active" bool NOT NULL DEFAULT 1)`,
				`CREATE TABLE "webhooks_delivery" ("id" integer NOT NULL PRIMARY KEY AUTOINCREMENT, "endpoint_id" integer NOT NULL REFERENCES "webhooks_endpoint" ("id") ON DELETE CASCADE, "event_type" varchar(100) NOT NULL, "http_status" integer NULL, "attempt" integer NOT NULL DEFAULT 1 CHECK ("attempt" >= 1), "created_at" datetime NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
				`CREATE INDEX "webhooks_delivery_ep_created_idx" ON "webhooks_delivery" ("endpoint_id", "created_at" DESC)`,
			},
		},
		// 16-20: Rails / ActiveRecord style
		{
			Name:   "16_rails_solid_queue_jobs",
			Origin: "Rails",
			DDLs: []string{
				`CREATE TABLE "solid_queue_jobs" ("id" integer PRIMARY KEY AUTOINCREMENT NOT NULL, "queue_name" varchar NOT NULL, "class_name" varchar NOT NULL, "arguments" text, "priority" integer DEFAULT 0 NOT NULL, "active_job_id" varchar, "scheduled_at" datetime, "finished_at" datetime, "created_at" datetime NOT NULL, "updated_at" datetime NOT NULL)`,
				`CREATE INDEX "index_solid_queue_jobs_on_active_job_id" ON "solid_queue_jobs" ("active_job_id")`,
				`CREATE INDEX "index_solid_queue_jobs_for_alerting" ON "solid_queue_jobs" ("scheduled_at", "finished_at") WHERE "finished_at" IS NULL`,
			},
		},
		{
			Name:   "17_rails_active_storage_blobs",
			Origin: "Rails",
			DDLs: []string{
				`CREATE TABLE "active_storage_blobs" ("id" integer PRIMARY KEY AUTOINCREMENT NOT NULL, "key" varchar NOT NULL, "filename" varchar NOT NULL, "content_type" varchar, "metadata" text, "service_name" varchar NOT NULL, "byte_size" bigint NOT NULL, "checksum" varchar, "created_at" datetime NOT NULL)`,
				`CREATE UNIQUE INDEX "index_active_storage_blobs_on_key" ON "active_storage_blobs" ("key")`,
				`CREATE TABLE "active_storage_attachments" ("id" integer PRIMARY KEY AUTOINCREMENT NOT NULL, "name" varchar NOT NULL, "record_type" varchar NOT NULL, "record_id" bigint NOT NULL, "blob_id" bigint NOT NULL, "created_at" datetime NOT NULL, CONSTRAINT "fk_rails_blob" FOREIGN KEY ("blob_id") REFERENCES "active_storage_blobs" ("id"))`,
				`CREATE UNIQUE INDEX "index_active_storage_attachments_uniqueness" ON "active_storage_attachments" ("record_type", "record_id", "name", "blob_id")`,
			},
		},
		{
			Name:   "18_rails_subscriptions_plans",
			Origin: "Rails",
			DDLs: []string{
				`CREATE TABLE "plans" ("id" integer PRIMARY KEY AUTOINCREMENT NOT NULL, "code" varchar NOT NULL UNIQUE, "monthly_cents" integer NOT NULL DEFAULT 0, "currency" varchar NOT NULL DEFAULT 'USD')`,
				`CREATE TABLE "subscriptions" ("id" integer PRIMARY KEY AUTOINCREMENT NOT NULL, "account_id" integer NOT NULL, "plan_id" integer NOT NULL, "status" varchar NOT NULL DEFAULT 'trialing', "canceled_at" datetime, CONSTRAINT "fk_subs_plan" FOREIGN KEY ("plan_id") REFERENCES "plans" ("id") ON DELETE RESTRICT)`,
				`CREATE UNIQUE INDEX "idx_subs_active_account" ON "subscriptions" ("account_id") WHERE "canceled_at" IS NULL`,
			},
		},
		{
			Name:   "19_rails_polymorphic_notifications",
			Origin: "Rails",
			DDLs: []string{
				`CREATE TABLE "notifications" ("id" integer PRIMARY KEY AUTOINCREMENT NOT NULL, "recipient_type" varchar NOT NULL, "recipient_id" integer NOT NULL, "kind" varchar NOT NULL, "payload" text DEFAULT '{}' NOT NULL, "read_at" datetime, "created_at" datetime NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
				`CREATE INDEX "idx_notifications_unread" ON "notifications" ("recipient_type", "recipient_id", "created_at" DESC) WHERE "read_at" IS NULL`,
			},
		},
		{
			Name:   "20_rails_ledger_entries",
			Origin: "Rails",
			DDLs: []string{
				`CREATE TABLE "ledger_accounts" ("id" integer PRIMARY KEY AUTOINCREMENT NOT NULL, "code" varchar NOT NULL UNIQUE, "name" varchar NOT NULL, "normal_balance" varchar NOT NULL CHECK ("normal_balance" IN ('debit', 'credit')))`,
				`CREATE TABLE "ledger_entries" ("id" integer PRIMARY KEY AUTOINCREMENT NOT NULL, "account_id" integer NOT NULL, "amount_cents" integer NOT NULL CHECK ("amount_cents" != 0), "memo" text, "posted_at" datetime NOT NULL DEFAULT CURRENT_TIMESTAMP, FOREIGN KEY ("account_id") REFERENCES "ledger_accounts" ("id") ON DELETE RESTRICT ON UPDATE RESTRICT)`,
				`CREATE INDEX "idx_ledger_entries_acct_posted" ON "ledger_entries" ("account_id", "posted_at" DESC)`,
			},
		},
		// 21-25: GORM style
		{
			Name:   "21_gorm_soft_delete_items",
			Origin: "GORM",
			DDLs: []string{
				`CREATE TABLE "items" ("id" integer PRIMARY KEY AUTOINCREMENT, "created_at" datetime, "updated_at" datetime, "deleted_at" datetime, "sku" text NOT NULL, "title" text NOT NULL, "qty" integer NOT NULL DEFAULT 0)`,
				`CREATE INDEX "idx_items_deleted_at" ON "items" ("deleted_at")`,
				`CREATE UNIQUE INDEX "idx_items_sku_alive" ON "items" ("sku") WHERE "deleted_at" IS NULL`,
			},
		},
		{
			Name:   "22_gorm_devices_telemetry",
			Origin: "GORM",
			DDLs: []string{
				`CREATE TABLE "devices" ("id" text PRIMARY KEY, "serial" text NOT NULL UNIQUE, "firmware" text NOT NULL DEFAULT '1.0.0', "last_seen" integer NOT NULL DEFAULT 0)`,
				`CREATE TABLE "telemetry" ("id" integer PRIMARY KEY AUTOINCREMENT, "device_id" text NOT NULL, "ts" integer NOT NULL, "temp_c" real NOT NULL, "battery_pct" integer NOT NULL CHECK ("battery_pct" BETWEEN 0 AND 100), CONSTRAINT "fk_telemetry_device" FOREIGN KEY ("device_id") REFERENCES "devices"("id") ON DELETE CASCADE)`,
				`CREATE INDEX "idx_telemetry_dev_ts" ON "telemetry" ("device_id", "ts" DESC)`,
			},
		},
		{
			Name:   "23_gorm_projects_tasks",
			Origin: "GORM",
			DDLs: []string{
				`CREATE TABLE "projects" ("id" integer PRIMARY KEY AUTOINCREMENT, "key" text NOT NULL UNIQUE COLLATE NOCASE, "name" text NOT NULL)`,
				`CREATE TABLE "tasks" ("id" integer PRIMARY KEY AUTOINCREMENT, "project_id" integer NOT NULL, "code" integer NOT NULL, "title" text NOT NULL, "done" numeric NOT NULL DEFAULT 0, UNIQUE ("project_id", "code"), FOREIGN KEY ("project_id") REFERENCES "projects"("id") ON DELETE CASCADE)`,
				`CREATE INDEX "idx_tasks_open" ON "tasks" ("project_id", "code") WHERE "done" = 0`,
			},
		},
		{
			Name:   "24_gorm_users_profiles_one_to_one",
			Origin: "GORM",
			DDLs: []string{
				`CREATE TABLE "accounts" ("id" integer PRIMARY KEY AUTOINCREMENT, "handle" text NOT NULL UNIQUE COLLATE NOCASE, "status" text NOT NULL DEFAULT 'active')`,
				`CREATE TABLE "profiles" ("account_id" integer PRIMARY KEY, "bio" text NOT NULL DEFAULT '', "avatar_url" text, "locale" text NOT NULL DEFAULT 'pt-BR', FOREIGN KEY ("account_id") REFERENCES "accounts"("id") ON DELETE CASCADE ON UPDATE CASCADE)`,
			},
		},
		{
			Name:   "25_gorm_short_urls",
			Origin: "GORM",
			DDLs: []string{
				`CREATE TABLE "short_urls" ("code" text PRIMARY KEY, "target_url" text NOT NULL CHECK (length("target_url") > 0), "clicks" integer NOT NULL DEFAULT 0, "expires_at" integer)`,
				`CREATE INDEX "idx_short_urls_exp" ON "short_urls" ("expires_at") WHERE "expires_at" IS NOT NULL`,
			},
		},
		// 26-30: Hand-written advanced SQLite SQL
		{
			Name:   "26_hand_kv_untyped_without_rowid",
			Origin: "Hand-written SQL",
			DDLs: []string{
				`CREATE TABLE "kv_store" ("k" TEXT PRIMARY KEY, "v" BLOB, "meta" TEXT DEFAULT '{}') WITHOUT ROWID`,
				`CREATE TABLE "loose_bag" ("id" INTEGER PRIMARY KEY, "raw_a", "raw_b" DEFAULT (1), "raw_c" COLLATE RTRIM)`,
			},
		},
		{
			Name:   "27_hand_strict_timeseries",
			Origin: "Hand-written SQL",
			DDLs: []string{
				`CREATE TABLE "metrics" ("series" TEXT NOT NULL, "ts" INTEGER NOT NULL, "val" REAL NOT NULL, "tag" TEXT NOT NULL DEFAULT '', PRIMARY KEY ("series", "ts")) STRICT, WITHOUT ROWID`,
				`CREATE INDEX "idx_metrics_ts" ON "metrics" ("ts" DESC)`,
			},
		},
		{
			Name:   "28_hand_composite_fk_and_set_default",
			Origin: "Hand-written SQL",
			DDLs: []string{
				`CREATE TABLE "tenants" ("region" TEXT NOT NULL, "code" TEXT NOT NULL, "name" TEXT NOT NULL, PRIMARY KEY ("region", "code"))`,
				`CREATE TABLE "workspaces" ("id" INTEGER PRIMARY KEY AUTOINCREMENT, "region" TEXT NOT NULL DEFAULT 'us', "tenant_code" TEXT NOT NULL DEFAULT 'default', "slug" TEXT NOT NULL, CONSTRAINT "uq_ws_tenant_slug" UNIQUE ("region", "tenant_code", "slug"), CONSTRAINT "fk_ws_tenant" FOREIGN KEY ("region", "tenant_code") REFERENCES "tenants" ("region", "code") ON DELETE SET DEFAULT ON UPDATE CASCADE)`,
			},
		},
		{
			Name:   "29_hand_expression_indexes_and_generated",
			Origin: "Hand-written SQL",
			DDLs: []string{
				`CREATE TABLE "contacts" ("id" INTEGER PRIMARY KEY AUTOINCREMENT, "first_name" TEXT NOT NULL, "last_name" TEXT NOT NULL, "full_name" TEXT GENERATED ALWAYS AS ("first_name" || ' ' || "last_name") VIRTUAL, "email" TEXT NOT NULL COLLATE NOCASE, "phone_digits" TEXT AS (replace("email", '@', '_')) STORED, "notes" TEXT DEFAULT NULL, CONSTRAINT "ck_email_at" CHECK (instr("email", '@') > 1))`,
				`CREATE UNIQUE INDEX "uq_contacts_email_norm" ON "contacts" (lower(trim("email")))`,
				`CREATE INDEX "idx_contacts_name_desc" ON "contacts" ("last_name" COLLATE NOCASE ASC, "first_name" COLLATE NOCASE DESC)`,
			},
		},
		{
			Name:   "30_hand_multiline_collate_and_binary_default",
			Origin: "Hand-written SQL",
			DDLs: []string{
				"CREATE TABLE \"documents\" (\n\t\"id\" INTEGER PRIMARY KEY AUTOINCREMENT,\n\t\"title\" TEXT NOT NULL COLLATE\n\t\tNOCASE,\n\t\"magic\" BLOB NOT NULL DEFAULT X'53545241',\n\t\"version\" INTEGER NOT NULL DEFAULT (1),\n\t\"checksum\" TEXT UNIQUE,\n\tCONSTRAINT \"ck_doc_ver\" CHECK (\"version\" >= 1)\n)",
				`CREATE INDEX "idx_documents_title" ON "documents" ("title" COLLATE NOCASE)`,
			},
		},
	}
}
