package servicedesk

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/str"
)

// MakeServiceCategory creates an active catalog category; the slug comes from the name.
// visibility "" = public.
func MakeServiceCategory(ctx context.Context, name string, parentID *int64, visibility Visibility) (ServiceCategory, error) {
	c := ServiceCategory{ParentID: parentID, Name: name, Slug: str.Slug(name), Visibility: string(cmp.Or(visibility, VisibilityPublic)), IsActive: true}
	return c, model.Create(ctx, &c)
}

// VisibleServiceCategories are the active categories by sort_order: public ones, plus internal
// ones when internal.
func VisibleServiceCategories(internal bool) *model.Builder[ServiceCategory] {
	q := model.Query[ServiceCategory]().WhereEq("is_active", true)
	if internal {
		q = q.WhereNe("visibility", string(VisibilityDraft))
	} else {
		q = q.WhereEq("visibility", string(VisibilityPublic))
	}
	return q.OrderBy("sort_order")
}

// Services lists the category's active services by sort_order.
func (c *ServiceCategory) Services(ctx context.Context) ([]Service, error) {
	return model.Query[Service]().WhereEq("category_id", c.ID).WhereEq("is_active", true).OrderBy("sort_order").Get(ctx)
}

// NewService is what a new service needs.
type NewService struct {
	CategoryID  int64
	Name        string
	Description string
	// DepartmentID gets the request's ticket.
	DepartmentID *int64
	// SLAPolicyID is used on the request's ticket instead of the matching policy.
	SLAPolicyID      *int64
	RequiresApproval bool
	// DefaultPriority "" = medium.
	DefaultPriority         TicketPriority
	ExpectedDurationMinutes *int
	// Visibility "" = public.
	Visibility Visibility
}

// NewFormField is a field to add with Service.AddField.
type NewFormField struct {
	Name     string
	Label    string
	Type     FormFieldType
	Required bool
	// Options are the allowed values for select / radio / checkbox.
	Options      []string
	Placeholder  string
	HelpText     string
	DefaultValue string
}

// MakeService creates an active service; the slug comes from the name.
func MakeService(ctx context.Context, n NewService) (Service, error) {
	s := Service{CategoryID: n.CategoryID, SLAPolicyID: n.SLAPolicyID, DepartmentID: n.DepartmentID, Name: n.Name,
		Slug: str.Slug(n.Name), Description: opt(n.Description), RequiresApproval: n.RequiresApproval,
		DefaultPriority: string(cmp.Or(n.DefaultPriority, Medium)), ExpectedDurationMinutes: n.ExpectedDurationMinutes,
		Visibility: string(cmp.Or(n.Visibility, VisibilityPublic)), IsActive: true}
	return s, model.Create(ctx, &s)
}

// FindServiceBySlug finds a service (a *db.NotFoundError when none).
func FindServiceBySlug(ctx context.Context, slug string) (Service, error) {
	return model.Query[Service]().WhereEq("slug", slug).First(ctx)
}

// AddField appends a field to the request form.
func (s *Service) AddField(ctx context.Context, f NewFormField) (ServiceFormField, error) {
	position, err := model.Query[ServiceFormField]().WhereEq("service_id", s.ID).Count(ctx)
	if err != nil {
		return ServiceFormField{}, err
	}
	field := ServiceFormField{ServiceID: s.ID, Name: f.Name, Label: f.Label, FieldType: string(f.Type), IsRequired: f.Required,
		Placeholder: opt(f.Placeholder), HelpText: opt(f.HelpText), DefaultValue: opt(f.DefaultValue), SortOrder: position}
	if len(f.Options) > 0 {
		field.Options = ptr(db.NewJSON(f.Options))
	}
	return field, model.Create(ctx, &field)
}

// Fields lists the form fields by sort_order.
func (s *Service) Fields(ctx context.Context) ([]ServiceFormField, error) {
	return model.Query[ServiceFormField]().WhereEq("service_id", s.ID).OrderBy("sort_order").OrderBy("id").Get(ctx)
}

// ReorderFields sets sort_order from the position of each field id in orderedIDs.
func (s *Service) ReorderFields(ctx context.Context, orderedIDs []int64) error {
	fields, err := s.Fields(ctx)
	if err != nil {
		return err
	}
	for i := range fields {
		if position := slices.Index(orderedIDs, fields[i].ID); position >= 0 {
			if err := model.Update(ctx, &fields[i], db.Values{"sort_order": position}); err != nil {
				return err
			}
		}
	}
	return nil
}

func isBlank(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	case []any:
		return len(v) == 0
	case []string:
		return len(v) == 0
	}
	return false
}

func textOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	data, _ := json.Marshal(v)
	return string(data)
}

func fieldValid(field ServiceFormField, value any) bool {
	var options []string
	if field.Options != nil {
		options = field.Options.V
	}
	text := textOf(value)
	switch FormFieldType(field.FieldType) {
	case FieldSelect, FieldRadio:
		return len(options) == 0 || slices.Contains(options, text)
	case FieldCheckbox:
		if len(options) == 0 {
			return true
		}
		switch items := value.(type) {
		case []string:
			return !slices.ContainsFunc(items, func(i string) bool { return !slices.Contains(options, i) })
		case []any:
			return !slices.ContainsFunc(items, func(i any) bool { s, ok := i.(string); return !ok || !slices.Contains(options, s) })
		}
		return slices.Contains(options, text)
	case FieldNumber:
		_, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		return err == nil
	case FieldEmail:
		user, host, ok := strings.Cut(text, "@")
		return ok && user != "" && strings.Contains(host, ".") && !strings.ContainsFunc(text, unicode.IsSpace)
	case FieldURL:
		return strings.HasPrefix(text, "https://") || strings.HasPrefix(text, "http://")
	}
	return true
}

// Validate checks formData against the form: required fields present, choices among the options,
// numbers, emails and URLs well formed. Unknown keys are kept as they are. A 422 error names every
// invalid field.
func (s *Service) Validate(ctx context.Context, formData map[string]any) error {
	fields, err := s.Fields(ctx)
	if err != nil {
		return err
	}
	var problems []string
	for _, field := range fields {
		value, ok := formData[field.Name]
		if !ok || isBlank(value) {
			if field.IsRequired {
				problems = append(problems, field.Label+" is required")
			}
			continue
		}
		if !fieldValid(field, value) {
			problems = append(problems, field.Label+" is invalid")
		}
	}
	if len(problems) > 0 {
		return invalid("%s.", strings.Join(problems, ", "))
	}
	return nil
}

// SubmitRequest requests service for requester. Validates the form, creates the request
// (pending), opens its ticket (SERVICE_DESK_CATALOG_AUTO_TICKET, default on; source
// service_request, the service's SLA policy when set) and, when the service requires approval, a
// first pending approval step. notes "" = none. Invalid form data or a ticket-creating service
// without a department is a 422 error.
func SubmitRequest(ctx context.Context, service Service, requester Actor, formData map[string]any, notes string) (ServiceRequest, error) {
	if !service.IsActive {
		return ServiceRequest{}, invalid("Service `%s` isn't available.", service.Name)
	}
	if err := service.Validate(ctx, formData); err != nil {
		return ServiceRequest{}, err
	}
	autoTicket := settings(ctx).CatalogAutoTicket
	if autoTicket && service.DepartmentID == nil {
		return ServiceRequest{}, invalid("Service `%s` has no department for its ticket.", service.Name)
	}
	if formData == nil {
		formData = map[string]any{}
	}
	request := ServiceRequest{UUID: str.UUID(), ServiceID: service.ID, RequesterType: requester.Kind, RequesterID: requester.ID,
		FormData: db.NewJSON(formData), Status: string(RequestPending), Notes: opt(notes)}
	if err := model.Create(ctx, &request); err != nil {
		return request, err
	}
	if autoTicket {
		description := notes
		if description == "" && service.Description != nil {
			description = *service.Description
		}
		if description == "" {
			description = service.Name
		}
		ticket, err := OpenTicket(ctx, requester, NewTicket{DepartmentID: *service.DepartmentID, Title: service.Name,
			Description: description, Priority: TicketPriority(service.DefaultPriority), Source: "service_request",
			Metadata: map[string]any{"service_request": request.UUID}})
		if err != nil {
			return request, err
		}
		if service.SLAPolicyID != nil {
			policy, err := model.Find[SLAPolicy](ctx, *service.SLAPolicyID)
			if err == nil {
				_, err = ticket.ApplySLA(ctx, &policy)
			}
			if err != nil && !db.IsNotFound(err) {
				return request, err
			}
		}
		if err := request.LinkTicket(ctx, &ticket); err != nil {
			return request, err
		}
	}
	if service.RequiresApproval {
		if _, err := request.AddApprovalStep(ctx, 1); err != nil {
			return request, err
		}
	}
	return request, emit(ctx, ServiceRequestCreated{Request: request})
}

// CurrentStatus is the request's status.
func (r *ServiceRequest) CurrentStatus() ServiceRequestStatus { return ServiceRequestStatus(r.Status) }

// LinkTicket links (or re-links) the request to ticket, logged on the ticket.
func (r *ServiceRequest) LinkTicket(ctx context.Context, ticket *Ticket) error {
	if err := model.Update(ctx, r, db.Values{"ticket_id": ticket.ID}); err != nil {
		return err
	}
	return logSystem(ctx, ticket.ID, ActionServiceRequestLinked, fmt.Sprintf("Service request %s linked.", r.UUID))
}

// Ticket is the request's ticket, or nil.
func (r *ServiceRequest) Ticket(ctx context.Context) (*Ticket, error) {
	if r.TicketID == nil {
		return nil, nil
	}
	t, err := model.Find[Ticket](ctx, *r.TicketID)
	if db.IsNotFound(err) {
		return nil, nil
	}
	return &t, err
}

// AddApprovalStep adds a pending approval step; ApprovalRequested fires for the first pending step
// only.
func (r *ServiceRequest) AddApprovalStep(ctx context.Context, stepOrder int) (ServiceRequestApproval, error) {
	approval := ServiceRequestApproval{ServiceRequestID: r.ID, Status: string(ApprovalPending), StepOrder: stepOrder}
	if err := model.Create(ctx, &approval); err != nil {
		return approval, err
	}
	next, err := r.NextPendingApproval(ctx)
	if err != nil || next == nil || next.ID != approval.ID {
		return approval, err
	}
	return approval, emit(ctx, ApprovalRequested{Approval: approval})
}

// Approvals lists the steps by step_order.
func (r *ServiceRequest) Approvals(ctx context.Context) ([]ServiceRequestApproval, error) {
	return model.Query[ServiceRequestApproval]().WhereEq("service_request_id", r.ID).OrderBy("step_order").OrderBy("id").Get(ctx)
}

// NextPendingApproval is the lowest pending step, or nil.
func (r *ServiceRequest) NextPendingApproval(ctx context.Context) (*ServiceRequestApproval, error) {
	approvals, err := r.Approvals(ctx)
	for i := range approvals {
		if approvals[i].Status == string(ApprovalPending) {
			return &approvals[i], err
		}
	}
	return nil, err
}

// ChangeStatus moves the request to to, dispatching ServiceRequestStatusChanged.
func (r *ServiceRequest) ChangeStatus(ctx context.Context, to ServiceRequestStatus) error {
	from := r.CurrentStatus()
	if from == to {
		return nil
	}
	if err := model.Update(ctx, r, db.Values{"status": string(to)}); err != nil {
		return err
	}
	return emit(ctx, ServiceRequestStatusChanged{Request: *r, From: from, To: to})
}

// RequestedBy are the requests by requester, newest first.
func RequestedBy(requester Actor) *model.Builder[ServiceRequest] {
	return model.Query[ServiceRequest]().WhereEq("requester_type", requester.Kind).WhereEq("requester_id", requester.ID).OrderByDesc("id")
}

// Decide decides this step as approver. A rejection rejects the request; when no step is left
// pending the request is approved, otherwise the next step is requested. comment "" = none. A step
// already decided is a 422 error.
func (a *ServiceRequestApproval) Decide(ctx context.Context, approver Actor, approved bool, comment string) (ServiceRequest, error) {
	if a.Status != string(ApprovalPending) {
		return ServiceRequest{}, invalid("This approval step was already decided.")
	}
	status := ApprovalRejected
	if approved {
		status = ApprovalApproved
	}
	if err := model.Update(ctx, a, db.Values{"approver_type": approver.Kind, "approver_id": approver.ID,
		"status": string(status), "comment": opt(comment), "decided_at": time.Now()}); err != nil {
		return ServiceRequest{}, err
	}
	if err := emit(ctx, ApprovalDecisionMade{Approval: *a}); err != nil {
		return ServiceRequest{}, err
	}
	request, err := model.Find[ServiceRequest](ctx, a.ServiceRequestID)
	if err != nil {
		return request, err
	}
	if !approved {
		return request, request.ChangeStatus(ctx, RequestRejected)
	}
	next, err := request.NextPendingApproval(ctx)
	if err != nil {
		return request, err
	}
	if next != nil {
		return request, emit(ctx, ApprovalRequested{Approval: *next})
	}
	return request, request.ChangeStatus(ctx, RequestApproved)
}
