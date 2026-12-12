package servicedesk

import (
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
)

// Department groups tickets and operators.
type Department struct {
	ID          int64
	Name        string
	Slug        string
	Description *string
	Email       *string
	IsActive    bool
	SortOrder   int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (Department) TableName() string { return "service_desk_departments" }

// DepartmentOperator is an operator of a department, with a role.
type DepartmentOperator struct {
	ID                 int64
	DepartmentID       int64
	OperatorType       string
	OperatorID         string
	Role               string
	EmailNotifications bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func (DepartmentOperator) TableName() string { return "service_desk_department_operator" }

// Category belongs to a department, optionally under a parent category.
type Category struct {
	ID           int64
	DepartmentID int64
	ParentID     *int64
	Name         string
	Slug         string
	Description  *string
	IsActive     bool
	SortOrder    int
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (Category) TableName() string { return "service_desk_categories" }

// BusinessHoursSchedule is a weekly working calendar in a timezone, with time slots and holidays.
type BusinessHoursSchedule struct {
	ID          int64
	Name        string
	Description *string
	// Timezone is an IANA name, e.g. America/Sao_Paulo.
	Timezone  string
	IsDefault bool
	IsActive  bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (BusinessHoursSchedule) TableName() string { return "service_desk_business_hours_schedules" }

// BusinessHoursTimeSlot is one working window of a schedule.
type BusinessHoursTimeSlot struct {
	ID         int64
	ScheduleID int64
	// DayOfWeek is 0 = Sunday ... 6 = Saturday.
	DayOfWeek int
	// StartTime and EndTime are HH:MM in the schedule's timezone.
	StartTime string
	EndTime   string
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (BusinessHoursTimeSlot) TableName() string { return "service_desk_business_hours_time_slots" }

// Holiday is a day off. Recurring holidays match every year on the same month and day.
type Holiday struct {
	ID          int64
	ScheduleID  int64
	Name        string
	Date        date.Date
	IsRecurring bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (Holiday) TableName() string { return "service_desk_holidays" }

// SLAConditions pick the tickets a policy covers; an empty list matches everything.
type SLAConditions struct {
	DepartmentIDs []int64  `json:"department_ids,omitempty"`
	CategoryIDs   []int64  `json:"category_ids,omitempty"`
	Priorities    []string `json:"priorities,omitempty"`
	Sources       []string `json:"sources,omitempty"`
}

// SLAPolicy holds targets per priority, on a business hours schedule. The first active policy
// (by sort_order) whose Conditions match the ticket applies.
type SLAPolicy struct {
	ID                      int64
	Name                    string
	Description             *string
	BusinessHoursScheduleID *int64
	Conditions              *db.JSON[SLAConditions]
	IsActive                bool
	SortOrder               int
	CreatedAt               time.Time
	UpdatedAt               time.Time
}

func (SLAPolicy) TableName() string { return "service_desk_sla_policies" }

// SLATarget is the minutes allowed per clock for one priority (nil = no target).
type SLATarget struct {
	ID                int64
	SLAPolicyID       int64 `db:"sla_policy_id"`
	Priority          string
	FirstResponseTime *int
	NextResponseTime  *int
	ResolutionTime    *int
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

func (SLATarget) TableName() string { return "service_desk_sla_targets" }

// Ticket is a service desk ticket.
type Ticket struct {
	ID   int64
	UUID string `db:"uuid"`
	// ReferenceNumber is SD-00042, from the id once inserted.
	ReferenceNumber string
	DepartmentID    int64
	CategoryID      *int64
	UserType        string
	UserID          string
	AssignedToType  *string
	AssignedToID    *string
	Title           string
	Description     string
	// Status is a TicketStatus value; read it with CurrentStatus.
	Status string
	// Priority is a TicketPriority value; read it with CurrentPriority.
	Priority       string
	Source         string
	EmailMessageID *string
	AppKey         *string
	SLAPolicyID    *int64 `db:"sla_policy_id"`
	ClosedAt       *time.Time
	DueAt          *time.Time
	LastRepliedAt  *time.Time
	// Metadata holds the requester and app snapshots, suggested_articles, plus anything the app
	// adds.
	Metadata  *db.JSON[map[string]any]
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (Ticket) TableName() string { return "service_desk_tickets" }

// TicketSLA is a ticket's SLA clocks.
type TicketSLA struct {
	ID                    int64
	TicketID              int64
	SLAPolicyID           int64 `db:"sla_policy_id"`
	PriorityAtAssignment  string
	FirstResponseDueAt    *time.Time
	NextResponseDueAt     *time.Time
	ResolutionDueAt       *time.Time
	FirstRespondedAt      *time.Time
	ResolvedAt            *time.Time
	FirstResponseBreached bool
	NextResponseBreached  bool
	ResolutionBreached    bool
	PausedMinutes         int
	PausedAt              *time.Time
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

func (TicketSLA) TableName() string { return "service_desk_ticket_sla" }

// TicketComment is a reply, an internal note or a system comment.
type TicketComment struct {
	ID         int64
	UUID       string `db:"uuid"`
	TicketID   int64
	AuthorType *string
	AuthorID   *string
	Body       string
	// CommentType is a CommentType value.
	CommentType    string
	IsInternal     bool
	EmailMessageID *string
	Metadata       *db.JSON[map[string]any]
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (TicketComment) TableName() string { return "service_desk_ticket_comments" }

// TicketAttachment is a file stored on a disk.
type TicketAttachment struct {
	ID             int64
	UUID           string `db:"uuid"`
	TicketID       int64
	CommentID      *int64
	UploadedByType string
	UploadedByID   string
	FileName       string
	FilePath       string
	Disk           string
	MimeType       *string
	FileSize       int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (TicketAttachment) TableName() string { return "service_desk_ticket_attachments" }

// TicketHistory is one audit entry.
type TicketHistory struct {
	ID            int64
	TicketID      int64
	PerformerType *string
	PerformerID   *string
	// Action is a HistoryAction value.
	Action      string
	Field       *string
	OldValue    *string
	NewValue    *string
	Description *string
	Metadata    *db.JSON[map[string]any]
	LoggedAt    time.Time
}

func (TicketHistory) TableName() string { return "service_desk_ticket_history" }

// TicketWatcher follows a ticket.
type TicketWatcher struct {
	ID          int64
	TicketID    int64
	WatcherType string
	WatcherID   string
	WatchedAt   time.Time
}

func (TicketWatcher) TableName() string { return "service_desk_ticket_watchers" }

// Tag labels tickets and articles.
type Tag struct {
	ID   int64
	Name string
	Slug string
	// Color is hex, e.g. #FF5733.
	Color       *string
	Description *string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (Tag) TableName() string { return "service_desk_tags" }

// Taggable links a tag to a record; TaggableType is ticket or kb_article.
type Taggable struct {
	ID           int64
	TagID        int64
	TaggableType string
	TaggableID   int64
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (Taggable) TableName() string { return "service_desk_taggables" }

// ServiceCategory groups catalog services.
type ServiceCategory struct {
	ID          int64
	ParentID    *int64
	Name        string
	Slug        string
	Description *string
	Icon        *string
	// Visibility is a Visibility value.
	Visibility string
	IsActive   bool
	SortOrder  int
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (ServiceCategory) TableName() string { return "service_desk_service_categories" }

// Service is something users can request from the catalog.
type Service struct {
	ID         int64
	CategoryID int64
	// SLAPolicyID is applied to the request's ticket instead of the matching policy.
	SLAPolicyID *int64 `db:"sla_policy_id"`
	// DepartmentID gets the request's ticket.
	DepartmentID     *int64
	Name             string
	Slug             string
	Description      *string
	LongDescription  *string
	Icon             *string
	RequiresApproval bool
	// DefaultPriority is a TicketPriority value.
	DefaultPriority         string
	ExpectedDurationMinutes *int
	// Visibility is a Visibility value.
	Visibility string
	IsActive   bool
	SortOrder  int
	Metadata   *db.JSON[map[string]any]
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (Service) TableName() string { return "service_desk_services" }

// ServiceFormField is one field of a service's request form.
type ServiceFormField struct {
	ID        int64
	ServiceID int64
	Name      string
	Label     string
	// FieldType is a FormFieldType value.
	FieldType  string
	IsRequired bool
	// Options are the choices for select / radio / checkbox fields.
	Options      *db.JSON[[]string]
	Placeholder  *string
	HelpText     *string
	DefaultValue *string
	SortOrder    int
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (ServiceFormField) TableName() string { return "service_desk_service_form_fields" }

// ServiceRequest is a catalog request.
type ServiceRequest struct {
	ID            int64
	UUID          string `db:"uuid"`
	ServiceID     int64
	TicketID      *int64
	RequesterType string
	RequesterID   string
	FormData      db.JSON[map[string]any]
	// Status is a ServiceRequestStatus value.
	Status    string
	Notes     *string
	Metadata  *db.JSON[map[string]any]
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (ServiceRequest) TableName() string { return "service_desk_service_requests" }

// ServiceRequestApproval is one approval step. Approver* is set by whoever decides.
type ServiceRequestApproval struct {
	ID               int64
	ServiceRequestID int64
	ApproverType     *string
	ApproverID       *string
	// Status is an ApprovalStatus value.
	Status    string
	Comment   *string
	StepOrder int
	DecidedAt *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (ServiceRequestApproval) TableName() string { return "service_desk_service_request_approvals" }

// KBCategory groups knowledge base articles.
type KBCategory struct {
	ID          int64
	ParentID    *int64
	Name        string
	Slug        string
	Description *string
	Icon        *string
	// Visibility is a Visibility value.
	Visibility string
	IsActive   bool
	SortOrder  int
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (KBCategory) TableName() string { return "service_desk_kb_categories" }

// KBArticle is a knowledge base article.
type KBArticle struct {
	ID         int64
	UUID       string `db:"uuid"`
	CategoryID int64
	Title      string
	Slug       string
	Content    string
	Excerpt    *string
	AuthorType string
	AuthorID   string
	// Status is an ArticleStatus value.
	Status string
	// Visibility is a Visibility value (public or internal).
	Visibility      string
	SEOTitle        *string `db:"seo_title"`
	SEODescription  *string `db:"seo_description"`
	ViewCount       int64
	HelpfulCount    int
	NotHelpfulCount int
	PublishedAt     *time.Time
	CurrentVersion  int
	Metadata        *db.JSON[map[string]any]
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (KBArticle) TableName() string { return "service_desk_kb_articles" }

// KBArticleVersion is a saved revision of an article.
type KBArticleVersion struct {
	ID            int64
	ArticleID     int64
	VersionNumber int
	Title         string
	Content       string
	Excerpt       *string
	EditorType    string
	EditorID      string
	ChangeNotes   *string
	VersionedAt   time.Time
}

func (KBArticleVersion) TableName() string { return "service_desk_kb_article_versions" }

// KBArticleFeedback is one "was this helpful?" answer.
type KBArticleFeedback struct {
	ID        int64
	ArticleID int64
	UserType  *string
	UserID    *string
	IsHelpful bool
	Comment   *string
	IPAddress *string `db:"ip_address"`
	GivenAt   time.Time
}

func (KBArticleFeedback) TableName() string { return "service_desk_kb_article_feedback" }

// KBArticleTicket links an article to a ticket.
type KBArticleTicket struct {
	ID        int64
	ArticleID int64
	TicketID  int64
	LinkedAt  time.Time
}

func (KBArticleTicket) TableName() string { return "service_desk_kb_article_ticket" }

func ptr[T any](v T) *T { return &v }

func opt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
