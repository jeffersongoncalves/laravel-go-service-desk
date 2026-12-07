// Package servicedesk is an IT service desk for Laravel for Go: tickets with departments,
// categories, comments, attachments, watchers, tags and an audit history; SLA policies with
// per-priority targets on business hours schedules (timezones, holidays, pauses, breach and
// near-breach checks); a service catalog with request forms and approvals; and a versioned
// knowledge base with feedback and ticket suggestions. Every change dispatches an event (see
// events.go).
package servicedesk

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	laravel "go.laravel.com"
	"go.laravel.com/web"
)

// Actor is who acts: a user type label and its id (any key type), plus optional display fields
// copied into metadata, so the ticket still names them after a rename or delete.
type Actor struct {
	Kind  string
	ID    string
	Name  string
	Email string
}

// NewActor returns an actor of kind with id (any key type).
func NewActor(kind string, id any) Actor { return Actor{Kind: kind, ID: fmt.Sprint(id)} }

// Named returns a copy with display fields.
func (a Actor) Named(name, email string) Actor {
	a.Name, a.Email = name, email
	return a
}

// Snapshot is {"name", "email"} with only the fields that are set.
func (a Actor) Snapshot() map[string]any {
	s := map[string]any{}
	if a.Name != "" {
		s["name"] = a.Name
	}
	if a.Email != "" {
		s["email"] = a.Email
	}
	return s
}

// TicketStatus is where a ticket is in its life.
type TicketStatus string

// Ticket statuses.
const (
	Open       TicketStatus = "open"
	Pending    TicketStatus = "pending"
	InProgress TicketStatus = "in_progress"
	OnHold     TicketStatus = "on_hold"
	Resolved   TicketStatus = "resolved"
	Closed     TicketStatus = "closed"
)

// Statuses lists every ticket status.
var Statuses = []TicketStatus{Open, Pending, InProgress, OnHold, Resolved, Closed}

// AllowedTransitions are the statuses s may move to. Closed goes back to Open only when reopening
// is allowed.
func (s TicketStatus) AllowedTransitions(allowReopen bool) []TicketStatus {
	switch s {
	case Open:
		return []TicketStatus{Pending, InProgress, OnHold, Resolved, Closed}
	case Pending:
		return []TicketStatus{Open, InProgress, OnHold, Resolved, Closed}
	case InProgress:
		return []TicketStatus{Pending, OnHold, Resolved, Closed}
	case OnHold:
		return []TicketStatus{Open, Pending, InProgress, Resolved, Closed}
	case Resolved:
		return []TicketStatus{Open, Closed}
	case Closed:
		if allowReopen {
			return []TicketStatus{Open}
		}
	}
	return nil
}

// CanTransitionTo reports whether s may move to to.
func (s TicketStatus) CanTransitionTo(to TicketStatus, allowReopen bool) bool {
	return slices.Contains(s.AllowedTransitions(allowReopen), to)
}

// IsOpen: Resolved and Closed are done; everything else is still being worked.
func (s TicketStatus) IsOpen() bool { return s != Resolved && s != Closed }

// ParseStatus checks a ticket status value.
func ParseStatus(value string) (TicketStatus, error) {
	if s := TicketStatus(value); slices.Contains(Statuses, s) {
		return s, nil
	}
	return "", invalid("Unknown TicketStatus `%s`.", value)
}

// TicketPriority is how urgent a ticket is.
type TicketPriority string

// Priorities.
const (
	Low    TicketPriority = "low"
	Medium TicketPriority = "medium"
	High   TicketPriority = "high"
	Urgent TicketPriority = "urgent"
)

// Priorities lists every priority, lowest first.
var Priorities = []TicketPriority{Low, Medium, High, Urgent}

// Weight is 1 (low) to 4 (urgent), for sorting.
func (p TicketPriority) Weight() int { return slices.Index(Priorities, p) + 1 }

// CommentType: Note is internal (operators only); System has no author.
type CommentType string

// Comment types.
const (
	Reply  CommentType = "reply"
	Note   CommentType = "note"
	System CommentType = "system"
)

// HistoryAction is what a history entry records.
type HistoryAction string

// History actions.
const (
	ActionCreated              HistoryAction = "created"
	ActionStatusChanged        HistoryAction = "status_changed"
	ActionPriorityChanged      HistoryAction = "priority_changed"
	ActionAssigned             HistoryAction = "assigned"
	ActionUnassigned           HistoryAction = "unassigned"
	ActionCommentAdded         HistoryAction = "comment_added"
	ActionAttachmentAdded      HistoryAction = "attachment_added"
	ActionAttachmentRemoved    HistoryAction = "attachment_removed"
	ActionClosed               HistoryAction = "closed"
	ActionReopened             HistoryAction = "reopened"
	ActionTagsChanged          HistoryAction = "tags_changed"
	ActionSLAApplied           HistoryAction = "sla_applied"
	ActionSLABreached          HistoryAction = "sla_breached"
	ActionServiceRequestLinked HistoryAction = "service_request_linked"
	ActionArticleLinked        HistoryAction = "article_linked"
)

// SLABreachType is which SLA clock ran out.
type SLABreachType string

// SLA clocks.
const (
	BreachFirstResponse SLABreachType = "first_response"
	BreachNextResponse  SLABreachType = "next_response"
	BreachResolution    SLABreachType = "resolution"
)

// ServiceRequestStatus is where a catalog request is.
type ServiceRequestStatus string

// Service request statuses.
const (
	RequestPending    ServiceRequestStatus = "pending"
	RequestApproved   ServiceRequestStatus = "approved"
	RequestRejected   ServiceRequestStatus = "rejected"
	RequestInProgress ServiceRequestStatus = "in_progress"
	RequestFulfilled  ServiceRequestStatus = "fulfilled"
	RequestCancelled  ServiceRequestStatus = "cancelled"
)

// ApprovalStatus is an approval step's decision.
type ApprovalStatus string

// Approval statuses.
const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalRejected ApprovalStatus = "rejected"
)

// FormFieldType is a service form field's input type.
type FormFieldType string

// Form field types.
const (
	FieldText     FormFieldType = "text"
	FieldTextarea FormFieldType = "textarea"
	FieldSelect   FormFieldType = "select"
	FieldCheckbox FormFieldType = "checkbox"
	FieldRadio    FormFieldType = "radio"
	FieldDate     FormFieldType = "date"
	FieldDateTime FormFieldType = "datetime"
	FieldFile     FormFieldType = "file"
	FieldNumber   FormFieldType = "number"
	FieldEmail    FormFieldType = "email"
	FieldURL      FormFieldType = "url"
	FieldTel      FormFieldType = "tel"
	FieldToggle   FormFieldType = "toggle"
)

// ArticleStatus is a knowledge base article's state.
type ArticleStatus string

// Article statuses.
const (
	ArticleStatusDraft     ArticleStatus = "draft"
	ArticleStatusPublished ArticleStatus = "published"
	ArticleStatusArchived  ArticleStatus = "archived"
)

// Visibility is who sees a catalog entry or a knowledge base article. VisibilityDraft hides a
// catalog entry.
type Visibility string

// Visibilities.
const (
	VisibilityPublic   Visibility = "public"
	VisibilityInternal Visibility = "internal"
	VisibilityDraft    Visibility = "draft"
)

func invalid(format string, args ...any) error {
	return &web.Error{Status: http.StatusUnprocessableEntity, Message: fmt.Sprintf(format, args...)}
}

// Config holds the package settings.
type Config struct {
	// ReferencePrefix: reference numbers are <prefix>-00042. Default SD.
	ReferencePrefix string
	// AllowReopen is SERVICE_DESK_ALLOW_REOPEN, default true: closed tickets may go back to open.
	AllowReopen bool
	// AutoCloseDays is SERVICE_DESK_AUTO_CLOSE_DAYS: service-desk:close-stale closes resolved
	// tickets idle this long (0 = not configured).
	AutoCloseDays int
	// AppKey and AppName (SERVICE_DESK_APP_KEY / SERVICE_DESK_APP_NAME) are stamped on tickets
	// when several apps share the tables.
	AppKey, AppName string
	// AttachmentDisk is SERVICE_DESK_ATTACHMENT_DISK, default local.
	AttachmentDisk    string
	AttachmentPath    string
	AllowedExtensions []string
	MaxFileSizeKB     int
	// SLAEnabled is SERVICE_DESK_SLA_ENABLED, default true.
	SLAEnabled bool
	// SLAAutoApply is SERVICE_DESK_SLA_AUTO_APPLY, default true: new tickets get the matching
	// policy.
	SLAAutoApply bool
	// NearBreachMinutes is SERVICE_DESK_NEAR_BREACH_MINUTES, default 30.
	NearBreachMinutes int
	// PauseOnStatuses pause the SLA clocks. Default OnHold.
	PauseOnStatuses []TicketStatus
	// DefaultScheduleID is SERVICE_DESK_DEFAULT_SCHEDULE_ID: the schedule for policies without
	// one (0 = the active default schedule).
	DefaultScheduleID int64
	// CatalogAutoTicket is SERVICE_DESK_CATALOG_AUTO_TICKET, default true: service requests open
	// a ticket.
	CatalogAutoTicket bool
	// KBEnabled is SERVICE_DESK_KB_ENABLED, default true (ticket suggestions).
	KBEnabled bool
	// KBVersioning is SERVICE_DESK_KB_VERSIONING, default true.
	KBVersioning bool
}

// DefaultConfig is the config without env vars.
func DefaultConfig() Config {
	return Config{ReferencePrefix: "SD", AllowReopen: true, AttachmentDisk: "local", AttachmentPath: "service-desk/attachments",
		AllowedExtensions: []string{"jpg", "jpeg", "png", "gif", "pdf", "doc", "docx", "xls", "xlsx", "csv", "txt", "zip"},
		MaxFileSizeKB:     10240, SLAEnabled: true, SLAAutoApply: true, NearBreachMinutes: 30,
		PauseOnStatuses: []TicketStatus{OnHold}, CatalogAutoTicket: true, KBEnabled: true, KBVersioning: true}
}

// ServiceDesk is the package.
type ServiceDesk struct {
	configure []func(cfg *Config)
	config    Config
}

// New returns the package. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *ServiceDesk {
	cfg := DefaultConfig()
	for _, c := range configure {
		c(&cfg)
	}
	return &ServiceDesk{configure: configure, config: cfg}
}

// Register reads SERVICE_DESK_*, adds the migration and the service-desk:* commands. Schedule
// the commands in the app.
func (s *ServiceDesk) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := DefaultConfig()
	cfg.AllowReopen = env.Bool("SERVICE_DESK_ALLOW_REOPEN", cfg.AllowReopen)
	cfg.AutoCloseDays = max(env.Int("SERVICE_DESK_AUTO_CLOSE_DAYS", 0), 0)
	cfg.AppKey = env.String("SERVICE_DESK_APP_KEY", "")
	cfg.AppName = env.String("SERVICE_DESK_APP_NAME", "")
	cfg.AttachmentDisk = env.String("SERVICE_DESK_ATTACHMENT_DISK", cfg.AttachmentDisk)
	cfg.SLAEnabled = env.Bool("SERVICE_DESK_SLA_ENABLED", cfg.SLAEnabled)
	cfg.SLAAutoApply = env.Bool("SERVICE_DESK_SLA_AUTO_APPLY", cfg.SLAAutoApply)
	cfg.NearBreachMinutes = env.Int("SERVICE_DESK_NEAR_BREACH_MINUTES", cfg.NearBreachMinutes)
	cfg.DefaultScheduleID = int64(env.Int("SERVICE_DESK_DEFAULT_SCHEDULE_ID", 0))
	cfg.CatalogAutoTicket = env.Bool("SERVICE_DESK_CATALOG_AUTO_TICKET", cfg.CatalogAutoTicket)
	cfg.KBEnabled = env.Bool("SERVICE_DESK_KB_ENABLED", cfg.KBEnabled)
	cfg.KBVersioning = env.Bool("SERVICE_DESK_KB_VERSIONING", cfg.KBVersioning)
	for _, c := range s.configure {
		c(&cfg)
	}
	s.config = cfg
	app.Services(s)
	app.Migrations(Migrations...)
	app.Commands(&CheckSLABreachesCommand{}, &CloseStaleCommand{})
	return nil
}

// From resolves the registered service.
func From(ctx context.Context) *ServiceDesk { return laravel.ServicesOf[*ServiceDesk](ctx) }

// Config returns the settings in use.
func (s *ServiceDesk) Config() Config { return s.config }

func settings(ctx context.Context) Config { return From(ctx).config }
