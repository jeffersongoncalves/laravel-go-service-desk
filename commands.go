package servicedesk

import (
	"context"
	"flag"

	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// CheckSLABreachesCommand is service-desk:check-sla-breaches [--dry-run] [--near MINUTES].
type CheckSLABreachesCommand struct {
	dryRun bool
	near   int
}

func (*CheckSLABreachesCommand) Name() string { return "service-desk:check-sla-breaches" }
func (*CheckSLABreachesCommand) Description() string {
	return "Flag SLA breaches and warn about clocks close to their due date"
}
func (c *CheckSLABreachesCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&c.dryRun, "dry-run", false, "Show what would be flagged without flagging or dispatching")
	flags.IntVar(&c.near, "near", 0, "Near-breach window in minutes (default: SERVICE_DESK_NEAR_BREACH_MINUTES)")
}
func (c *CheckSLABreachesCommand) Run(ctx context.Context, out *console.Console) error {
	verb := "Flagged"
	if c.dryRun {
		verb = "Would flag"
	}
	breaches, err := CheckBreaches(ctx, c.dryRun)
	if err != nil {
		return err
	}
	for _, b := range breaches {
		out.Linef("  %s %s breach: %s", verb, b.Kind, b.Ticket.ReferenceNumber)
	}
	near, err := CheckNearBreaches(ctx, c.near, c.dryRun)
	if err != nil {
		return err
	}
	for _, w := range near {
		out.Linef("  Near %s breach: %s (%d min left)", w.Kind, w.Ticket.ReferenceNumber, w.MinutesRemaining)
	}
	out.Infof("%d breach(es), %d near breach(es).", len(breaches), len(near))
	return nil
}

// CloseStaleCommand is service-desk:close-stale [--days N] [--status resolved] [--dry-run].
type CloseStaleCommand struct {
	days   int
	status string
	dryRun bool
}

func (*CloseStaleCommand) Name() string        { return "service-desk:close-stale" }
func (*CloseStaleCommand) Description() string { return "Close tickets idle for a number of days" }
func (c *CloseStaleCommand) Flags(flags *flag.FlagSet) {
	flags.IntVar(&c.days, "days", 0, "Days of inactivity (default: SERVICE_DESK_AUTO_CLOSE_DAYS)")
	flags.StringVar(&c.status, "status", string(Resolved), "Only tickets in this status")
	flags.BoolVar(&c.dryRun, "dry-run", false, "Show what would be closed without closing")
}
func (c *CloseStaleCommand) Run(ctx context.Context, out *console.Console) error {
	days := c.days
	if days <= 0 {
		days = settings(ctx).AutoCloseDays
	}
	if days <= 0 {
		out.Info("Auto-close is not configured. Set SERVICE_DESK_AUTO_CLOSE_DAYS or use --days.")
		return nil
	}
	status, err := ParseStatus(c.status)
	if err != nil {
		return err
	}
	tickets, err := CloseStale(ctx, days, status, c.dryRun)
	if err != nil {
		return err
	}
	verb := "Closed"
	if c.dryRun {
		verb = "Would close"
	}
	for _, t := range tickets {
		out.Linef("  %s: %s - %s", verb, t.ReferenceNumber, t.Title)
	}
	out.Infof("%s %d stale ticket(s).", verb, len(tickets))
	return nil
}

// Migrations creates the service desk tables; Register adds them. Actors (requesters, operators,
// authors) are kind + id strings: any user model, any key type.
var Migrations = []db.Migration{{Name: "2026_12_07_200000_create_service_desk_tables", Run: func(ctx context.Context) error {
	tables := []struct {
		name  string
		build func(t *schema.Blueprint)
	}{
		{"service_desk_departments", func(t *schema.Blueprint) {
			t.ID()
			t.String("name").Unique()
			t.String("slug").Unique()
			t.Text("description").Nullable()
			t.String("email").Nullable()
			t.Boolean("is_active").Default(true)
			t.Integer("sort_order").Default(0)
			t.Timestamps()
		}},
		{"service_desk_department_operator", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("department_id").References("service_desk_departments").CascadeOnDelete()
			t.String("operator_type")
			t.String("operator_id")
			t.String("role").Length(32).Default("operator")
			t.Boolean("email_notifications").Default(true)
			t.Timestamps()
			t.Unique("department_id", "operator_type", "operator_id")
			t.Index("operator_type", "operator_id")
		}},
		{"service_desk_categories", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("department_id").References("service_desk_departments").CascadeOnDelete()
			t.BigInteger("parent_id").Nullable()
			t.String("name")
			t.String("slug")
			t.Text("description").Nullable()
			t.Boolean("is_active").Default(true)
			t.Integer("sort_order").Default(0)
			t.Timestamps()
			t.Unique("department_id", "slug")
		}},
		{"service_desk_business_hours_schedules", func(t *schema.Blueprint) {
			t.ID()
			t.String("name").Unique()
			t.Text("description").Nullable()
			t.String("timezone").Length(64).Default("UTC")
			t.Boolean("is_default").Default(false)
			t.Boolean("is_active").Default(true)
			t.Timestamps()
		}},
		{"service_desk_business_hours_time_slots", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("schedule_id").References("service_desk_business_hours_schedules").CascadeOnDelete()
			// 0 = Sunday ... 6 = Saturday; times are "HH:MM" in the schedule's timezone.
			t.Integer("day_of_week")
			t.String("start_time").Length(8)
			t.String("end_time").Length(8)
			t.Timestamps()
			t.Index("schedule_id", "day_of_week")
		}},
		{"service_desk_holidays", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("schedule_id").References("service_desk_business_hours_schedules").CascadeOnDelete()
			t.String("name")
			t.Date("date")
			t.Boolean("is_recurring").Default(false)
			t.Timestamps()
			t.Unique("schedule_id", "date")
		}},
		{"service_desk_sla_policies", func(t *schema.Blueprint) {
			t.ID()
			t.String("name").Unique()
			t.Text("description").Nullable()
			t.BigInteger("business_hours_schedule_id").Nullable()
			t.JSON("conditions").Nullable()
			t.Boolean("is_active").Default(true)
			t.Integer("sort_order").Default(0)
			t.Timestamps()
		}},
		{"service_desk_sla_targets", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("sla_policy_id").References("service_desk_sla_policies").CascadeOnDelete()
			t.String("priority").Length(16)
			t.Integer("first_response_time").Nullable()
			t.Integer("next_response_time").Nullable()
			t.Integer("resolution_time").Nullable()
			t.Timestamps()
			t.Unique("sla_policy_id", "priority")
		}},
		{"service_desk_tickets", func(t *schema.Blueprint) {
			t.ID()
			t.String("uuid").Length(36).Unique()
			t.String("reference_number").Length(64).Unique()
			t.ForeignID("department_id").References("service_desk_departments")
			t.BigInteger("category_id").Nullable()
			t.String("user_type")
			t.String("user_id")
			t.String("assigned_to_type").Nullable()
			t.String("assigned_to_id").Nullable()
			t.String("title")
			t.LongText("description")
			t.String("status").Length(32).Default("open")
			t.String("priority").Length(16).Default("medium")
			t.String("source").Length(32).Default("web")
			t.String("app_key").Length(64).Nullable()
			t.BigInteger("sla_policy_id").Nullable()
			t.Timestamp("closed_at").Nullable()
			t.Timestamp("due_at").Nullable()
			t.Timestamp("last_replied_at").Nullable()
			t.JSON("metadata").Nullable()
			t.Timestamps()
			t.Index("user_type", "user_id")
			t.Index("assigned_to_type", "assigned_to_id")
			t.Index("status", "priority")
			t.Index("department_id", "status")
			t.Index("app_key")
		}},
		{"service_desk_ticket_sla", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("ticket_id").References("service_desk_tickets").CascadeOnDelete()
			t.BigInteger("sla_policy_id")
			t.String("priority_at_assignment").Length(16)
			for _, c := range []string{"first_response_due_at", "next_response_due_at", "resolution_due_at", "first_responded_at", "resolved_at"} {
				t.Timestamp(c).Nullable()
			}
			t.Boolean("first_response_breached").Default(false)
			t.Boolean("next_response_breached").Default(false)
			t.Boolean("resolution_breached").Default(false)
			t.Integer("paused_minutes").Default(0)
			t.Timestamp("paused_at").Nullable()
			t.Timestamps()
			t.Unique("ticket_id")
		}},
		{"service_desk_ticket_comments", func(t *schema.Blueprint) {
			t.ID()
			t.String("uuid").Length(36).Unique()
			t.ForeignID("ticket_id").References("service_desk_tickets").CascadeOnDelete()
			t.String("author_type").Nullable()
			t.String("author_id").Nullable()
			t.LongText("body")
			t.String("comment_type").Length(16).Default("reply")
			t.Boolean("is_internal").Default(false)
			t.JSON("metadata").Nullable()
			t.Timestamps()
			t.Index("author_type", "author_id")
		}},
		{"service_desk_ticket_attachments", func(t *schema.Blueprint) {
			t.ID()
			t.String("uuid").Length(36).Unique()
			t.ForeignID("ticket_id").References("service_desk_tickets").CascadeOnDelete()
			t.BigInteger("comment_id").Nullable()
			t.String("uploaded_by_type")
			t.String("uploaded_by_id")
			t.String("file_name")
			t.String("file_path").Length(512)
			t.String("disk").Length(32).Default("local")
			t.String("mime_type").Length(128).Nullable()
			t.BigInteger("file_size")
			t.Timestamps()
		}},
		{"service_desk_ticket_history", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("ticket_id").References("service_desk_tickets").CascadeOnDelete()
			t.String("performer_type").Nullable()
			t.String("performer_id").Nullable()
			t.String("action").Length(64)
			t.String("field").Length(64).Nullable()
			t.Text("old_value").Nullable()
			t.Text("new_value").Nullable()
			t.Text("description").Nullable()
			t.JSON("metadata").Nullable()
			t.Timestamp("logged_at")
			t.Index("ticket_id", "logged_at")
		}},
		{"service_desk_ticket_watchers", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("ticket_id").References("service_desk_tickets").CascadeOnDelete()
			t.String("watcher_type")
			t.String("watcher_id")
			t.Timestamp("watched_at")
			t.Unique("ticket_id", "watcher_type", "watcher_id")
		}},
		{"service_desk_tags", func(t *schema.Blueprint) {
			t.ID()
			t.String("name").Unique()
			t.String("slug").Unique()
			t.String("color").Length(7).Nullable()
			t.Text("description").Nullable()
			t.Timestamps()
		}},
		{"service_desk_taggables", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("tag_id").References("service_desk_tags").CascadeOnDelete()
			t.String("taggable_type").Length(32)
			t.BigInteger("taggable_id")
			t.Timestamps()
			t.Unique("tag_id", "taggable_type", "taggable_id")
			t.Index("taggable_type", "taggable_id")
		}},
		{"service_desk_service_categories", func(t *schema.Blueprint) {
			t.ID()
			t.BigInteger("parent_id").Nullable()
			t.String("name")
			t.String("slug").Unique()
			t.Text("description").Nullable()
			t.String("icon").Nullable()
			t.String("visibility").Length(16).Default("public")
			t.Boolean("is_active").Default(true)
			t.Integer("sort_order").Default(0)
			t.Timestamps()
		}},
		{"service_desk_services", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("category_id").References("service_desk_service_categories")
			t.BigInteger("sla_policy_id").Nullable()
			t.BigInteger("department_id").Nullable()
			t.String("name")
			t.String("slug").Unique()
			t.Text("description").Nullable()
			t.LongText("long_description").Nullable()
			t.String("icon").Nullable()
			t.Boolean("requires_approval").Default(false)
			t.String("default_priority").Length(16).Default("medium")
			t.Integer("expected_duration_minutes").Nullable()
			t.String("visibility").Length(16).Default("public")
			t.Boolean("is_active").Default(true)
			t.Integer("sort_order").Default(0)
			t.JSON("metadata").Nullable()
			t.Timestamps()
		}},
		{"service_desk_service_form_fields", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("service_id").References("service_desk_services").CascadeOnDelete()
			t.String("name")
			t.String("label")
			t.String("field_type").Length(32)
			t.Boolean("is_required").Default(false)
			t.JSON("options").Nullable()
			t.Text("placeholder").Nullable()
			t.Text("help_text").Nullable()
			t.String("default_value").Nullable()
			t.Integer("sort_order").Default(0)
			t.Timestamps()
		}},
		{"service_desk_service_requests", func(t *schema.Blueprint) {
			t.ID()
			t.String("uuid").Length(36).Unique()
			t.ForeignID("service_id").References("service_desk_services")
			t.BigInteger("ticket_id").Nullable()
			t.String("requester_type")
			t.String("requester_id")
			t.JSON("form_data")
			t.String("status").Length(32).Default("pending")
			t.Text("notes").Nullable()
			t.JSON("metadata").Nullable()
			t.Timestamps()
			t.Index("requester_type", "requester_id")
		}},
		{"service_desk_service_request_approvals", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("service_request_id").References("service_desk_service_requests").CascadeOnDelete()
			t.String("approver_type").Nullable()
			t.String("approver_id").Nullable()
			t.String("status").Length(16).Default("pending")
			t.Text("comment").Nullable()
			t.Integer("step_order").Default(1)
			t.Timestamp("decided_at").Nullable()
			t.Timestamps()
		}},
		{"service_desk_kb_categories", func(t *schema.Blueprint) {
			t.ID()
			t.BigInteger("parent_id").Nullable()
			t.String("name")
			t.String("slug").Unique()
			t.Text("description").Nullable()
			t.String("icon").Nullable()
			t.String("visibility").Length(16).Default("public")
			t.Boolean("is_active").Default(true)
			t.Integer("sort_order").Default(0)
			t.Timestamps()
		}},
		{"service_desk_kb_articles", func(t *schema.Blueprint) {
			t.ID()
			t.String("uuid").Length(36).Unique()
			t.ForeignID("category_id").References("service_desk_kb_categories")
			t.String("title")
			t.String("slug").Unique()
			t.LongText("content")
			t.Text("excerpt").Nullable()
			t.String("author_type")
			t.String("author_id")
			t.String("status").Length(16).Default("draft")
			t.String("visibility").Length(16).Default("public")
			t.String("seo_title").Nullable()
			t.Text("seo_description").Nullable()
			t.BigInteger("view_count").Default(0)
			t.Integer("helpful_count").Default(0)
			t.Integer("not_helpful_count").Default(0)
			t.Timestamp("published_at").Nullable()
			t.Integer("current_version").Default(1)
			t.JSON("metadata").Nullable()
			t.Timestamps()
		}},
		{"service_desk_kb_article_versions", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("article_id").References("service_desk_kb_articles").CascadeOnDelete()
			t.Integer("version_number")
			t.String("title")
			t.LongText("content")
			t.Text("excerpt").Nullable()
			t.String("editor_type")
			t.String("editor_id")
			t.Text("change_notes").Nullable()
			t.Timestamp("versioned_at")
			t.Unique("article_id", "version_number")
		}},
		{"service_desk_kb_article_feedback", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("article_id").References("service_desk_kb_articles").CascadeOnDelete()
			t.String("user_type").Nullable()
			t.String("user_id").Nullable()
			t.Boolean("is_helpful")
			t.Text("comment").Nullable()
			t.String("ip_address").Length(45).Nullable()
			t.Timestamp("given_at")
		}},
		{"service_desk_kb_article_ticket", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("article_id").References("service_desk_kb_articles").CascadeOnDelete()
			t.ForeignID("ticket_id").References("service_desk_tickets").CascadeOnDelete()
			t.Timestamp("linked_at")
			t.Unique("article_id", "ticket_id")
		}},
	}
	for _, table := range tables {
		if err := schema.Create(ctx, table.name, table.build); err != nil {
			return err
		}
	}
	return nil
}}}
