package servicedesk

import (
	"context"
	"regexp"
	"time"

	"go.laravel.com/model"
)

// CannedResponse is a reply template operators insert into a ticket. DepartmentID nil = every
// department.
type CannedResponse struct {
	ID           int64
	DepartmentID *int64
	Title        string
	Body         string
	IsActive     bool
	SortOrder    int
	CreatedAt    time.Time
	UpdatedAt    time.Time
	DeletedAt    *time.Time
}

func (CannedResponse) TableName() string { return "service_desk_canned_responses" }

// CannedResponses queries the active responses for a department plus the ones for every
// department, by sort_order then title. departmentID nil = only the ones for every department.
func CannedResponses(departmentID *int64) *model.Builder[CannedResponse] {
	q := model.Query[CannedResponse]().WhereNull("deleted_at").WhereEq("is_active", true)
	if departmentID != nil {
		q = q.WhereGroup(func(q *model.Builder[CannedResponse]) *model.Builder[CannedResponse] {
			return q.WhereNull("department_id").OrWhereEq("department_id", *departmentID)
		})
	} else {
		q = q.WhereNull("department_id")
	}
	return q.OrderBy("sort_order").OrderBy("title")
}

// CannedVariable resolves a {{name}} placeholder of a canned response. operator is nil when
// nobody acts.
type CannedVariable func(ctx context.Context, t Ticket, operator *Actor) (string, error)

var placeholder = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.]+)\s*\}\}`)

func snapshotField(t Ticket, key, field string) string {
	if t.Metadata == nil {
		return ""
	}
	s, _ := t.Metadata.V[key].(map[string]any)
	v, _ := s[field].(string)
	return v
}

// Render fills the {{name}} placeholders of the body: ticket.reference, ticket.title,
// ticket.status, ticket.priority, requester.name, requester.email, operator.name, operator.email,
// then Config.CannedVariables (which may override those). An unknown placeholder stays as written,
// so a typo shows.
func (c CannedResponse) Render(ctx context.Context, t Ticket, operator *Actor) (string, error) {
	vars := map[string]string{"ticket.reference": t.ReferenceNumber, "ticket.title": t.Title, "ticket.status": t.Status,
		"ticket.priority": t.Priority, "requester.name": snapshotField(t, "requester", "name"),
		"requester.email": snapshotField(t, "requester", "email")}
	if operator != nil {
		vars["operator.name"], vars["operator.email"] = operator.Name, operator.Email
	}
	for name, resolve := range settings(ctx).CannedVariables {
		value, err := resolve(ctx, t, operator)
		if err != nil {
			return "", err
		}
		vars[name] = value
	}
	return placeholder.ReplaceAllStringFunc(c.Body, func(match string) string {
		if value, ok := vars[placeholder.FindStringSubmatch(match)[1]]; ok {
			return value
		}
		if operator == nil && (match == "{{operator.name}}" || match == "{{operator.email}}") {
			return ""
		}
		return match
	}), nil
}
