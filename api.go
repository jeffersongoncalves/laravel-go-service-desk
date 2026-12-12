package servicedesk

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// APIClient is a satellite app allowed on the signed ticket API.
type APIClient struct {
	// Secrets: keep the current one first and the previous one second to rotate without a flag
	// day.
	Secrets []string
	// ActorTypes are the actor kinds the app may act as. Claiming another one is a 422.
	ActorTypes []string
}

// Signature headers of the ticket API.
const (
	HeaderApp       = "X-Service-Desk-App"
	HeaderTimestamp = "X-Service-Desk-Timestamp"
	HeaderNonce     = "X-Service-Desk-Nonce"
	HeaderSignature = "X-Service-Desk-Signature"
)

// Signature is the X-Service-Desk-Signature value: "sha256=" + HMAC-SHA256 with secret of the
// app key, method, request URI (path and query as sent), timestamp, nonce and the body's SHA-256,
// one per line. Signing the app key, method and path keeps a signature from being relabeled or
// replayed on another endpoint.
func Signature(secret, appKey, method, requestURI, timestamp, nonce string, body []byte) string {
	digest := sha256.Sum256(body)
	canonical := strings.Join([]string{appKey, strings.ToUpper(method), requestURI, timestamp, nonce, hex.EncodeToString(digest[:])}, "\n")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(canonical))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

var nonceFormat = regexp.MustCompile(`^[a-f0-9]{32}$`)

type apiAppKey struct{}

// verifyAPI is the signature middleware: one generic 401 for every failure (unknown app, bad
// signature, stale timestamp, replayed nonce), so a caller can't probe which check failed.
func (s *ServiceDesk) verifyAPI(r *web.Request, next web.Next) *web.Response {
	cfg := s.config
	limit := int64(cfg.MaxInlineAttachmentKB)*1024*4/3 + 64<<10
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, limit))
	if err != nil {
		return web.Abort(http.StatusRequestEntityTooLarge)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	denied := web.Fail(&web.Error{Status: http.StatusUnauthorized, Message: "Invalid signature."})
	app, timestamp, nonce, signature := r.Header.Get(HeaderApp), r.Header.Get(HeaderTimestamp), r.Header.Get(HeaderNonce), r.Header.Get(HeaderSignature)
	client, known := cfg.APIClients[app]
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if !known || err != nil || !nonceFormat.MatchString(nonce) || signature == "" ||
		time.Since(time.Unix(seconds, 0)).Abs() > cfg.APITolerance {
		return denied
	}
	matched := false
	for _, secret := range client.Secrets {
		if secret != "" && hmac.Equal([]byte(Signature(secret, app, r.Method, r.URL.RequestURI(), timestamp, nonce, body)), []byte(signature)) {
			matched = true
		}
	}
	if !matched {
		return denied
	}
	// A nonce only needs remembering while its timestamp would still pass.
	if fresh, err := cache.Add(r, "service-desk-api-nonce:"+app+":"+nonce, true, cfg.APITolerance+time.Minute); err != nil {
		return web.Fail(err)
	} else if !fresh {
		return denied
	}
	return next(r.WithContext(context.WithValue(r.Context(), apiAppKey{}, app)))
}

func (s *ServiceDesk) apiRoutes(route *routing.Router, throttle []web.Middleware) {
	mw := append(slices.Clone(throttle), web.MiddlewareFunc(s.verifyAPI))
	add := func(r *routing.Route, name string) { r.Name("service-desk.api." + name).Middleware(mw...) }
	add(route.Get("/tickets", s.apiIndex), "tickets.index")
	add(route.Post("/tickets", s.apiStore), "tickets.store")
	add(route.Get("/tickets/by-reference", s.apiShowByReference), "tickets.show-by-reference")
	add(route.Get("/tickets/{uuid}", s.apiShow), "tickets.show")
	add(route.Patch("/tickets/{uuid}", s.apiUpdate), "tickets.update")
	add(route.Post("/tickets/{uuid}/status", s.apiChangeStatus), "tickets.change-status")
	add(route.Get("/tickets/{uuid}/attachments", s.apiAttachments), "tickets.attachments.index")
	add(route.Post("/tickets/{uuid}/attachments", s.apiAttach), "tickets.attachments.store")
	add(route.Get("/tickets/{uuid}/attachments/{attachment}", s.apiAttachment), "tickets.attachments.show")
	add(route.Post("/tickets/{uuid}/comments", s.apiComment), "tickets.comments.store")
	add(route.Get("/departments", s.apiDepartments), "departments.index")
	add(route.Get("/departments/{department}/categories", s.apiCategories), "departments.categories")
}

// RemoteActor is who a satellite app says is acting; the signature vouches for it.
type RemoteActor struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

func apiApp(r *web.Request) string { app, _ := r.Context().Value(apiAppKey{}).(string); return app }

func (s *ServiceDesk) actor(r *web.Request, a *RemoteActor) (Actor, error) {
	if a == nil || a.Type == "" || a.ID == "" {
		return Actor{}, invalid("The actor field is required.")
	}
	if !slices.Contains(s.config.APIClients[apiApp(r)].ActorTypes, a.Type) {
		return Actor{}, invalid("This app is not allowed to assert that actor type.")
	}
	return Actor{Kind: a.Type, ID: a.ID, Name: a.Name, Email: a.Email}, nil
}

func decode(r *web.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return invalid("The request body must be a JSON object.")
	}
	return nil
}

var ticketNotFound = &web.Error{Status: http.StatusNotFound, Message: "Ticket not found."}

// scoped finds a ticket of the calling app; another app's ticket is a 404, so its uuid can't
// even be confirmed.
func scoped(r *web.Request, find func() (Ticket, error)) (Ticket, error) {
	t, err := find()
	if db.IsNotFound(err) || (err == nil && (t.AppKey == nil || *t.AppKey != apiApp(r))) {
		return t, ticketNotFound
	}
	return t, err
}

func (s *ServiceDesk) ticketOf(r *web.Request) (Ticket, error) {
	return scoped(r, func() (Ticket, error) { return FindByUUID(r, r.PathValue("uuid")) })
}

func iso(t *time.Time) *string {
	if t == nil {
		return nil
	}
	return ptr(t.Format(time.RFC3339))
}

func nonEmpty(s string) *string { return opt(s) }

// ticketResource keys on uuid, never the id, and lists exactly what a satellite may see.
func ticketResource(t Ticket) map[string]any {
	return map[string]any{"uuid": t.UUID, "reference_number": t.ReferenceNumber, "department_id": t.DepartmentID,
		"category_id": t.CategoryID, "title": t.Title, "description": t.Description, "status": t.Status,
		"priority": t.Priority, "source": t.Source, "requester_name": nonEmpty(snapshotField(t, "requester", "name")),
		"requester_email": nonEmpty(snapshotField(t, "requester", "email")), "due_at": iso(t.DueAt),
		"closed_at": iso(t.ClosedAt), "created_at": iso(&t.CreatedAt), "updated_at": iso(&t.UpdatedAt)}
}

func attachmentResource(a TicketAttachment) map[string]any {
	return map[string]any{"uuid": a.UUID, "file_name": a.FileName, "mime_type": a.MimeType, "file_size": a.FileSize,
		"created_at": iso(&a.CreatedAt)}
}

func data(v any) *web.Response { return web.JSON(map[string]any{"data": v}) }

func (s *ServiceDesk) apiStore(r *web.Request) *web.Response {
	var in struct {
		DepartmentID int64        `json:"department_id"`
		CategoryID   *int64       `json:"category_id"`
		Title        string       `json:"title"`
		Description  string       `json:"description"`
		Priority     string       `json:"priority"`
		Source       string       `json:"source"`
		Actor        *RemoteActor `json:"actor"`
	}
	if err := decode(r, &in); err != nil {
		return web.Fail(err)
	}
	actor, err := s.actor(r, in.Actor)
	if err != nil {
		return web.Fail(err)
	}
	if in.DepartmentID == 0 || strings.TrimSpace(in.Title) == "" || len(in.Title) > 255 || strings.TrimSpace(in.Description) == "" {
		return web.Fail(invalid("department_id, title (at most 255 characters) and description are required."))
	}
	if in.Priority != "" && !slices.Contains(Priorities, TicketPriority(in.Priority)) {
		return web.Fail(invalid("Unknown priority `%s`.", in.Priority))
	}
	if _, err := model.Find[Department](r, in.DepartmentID); db.IsNotFound(err) {
		return web.Fail(invalid("Unknown department %d.", in.DepartmentID))
	}
	t, err := OpenTicket(r, actor, NewTicket{DepartmentID: in.DepartmentID, CategoryID: in.CategoryID, Title: in.Title,
		Description: in.Description, Priority: TicketPriority(in.Priority), Source: in.Source, AppKey: apiApp(r)})
	if err != nil {
		return web.Fail(err)
	}
	return data(ticketResource(t)).WithStatus(http.StatusCreated)
}

func (s *ServiceDesk) apiShow(r *web.Request) *web.Response {
	t, err := s.ticketOf(r)
	if err != nil {
		return web.Fail(err)
	}
	return data(ticketResource(t))
}

func (s *ServiceDesk) apiShowByReference(r *web.Request) *web.Response {
	t, err := scoped(r, func() (Ticket, error) { return FindByReference(r, r.URL.Query().Get("reference")) })
	if err != nil {
		return web.Fail(err)
	}
	return data(ticketResource(t))
}

// apiIndex lists the actor's own tickets of the calling app: ?actor[type]=&actor[id]=, optional
// status, priority, page and per_page (default 15, at most 100).
func (s *ServiceDesk) apiIndex(r *web.Request) *web.Response {
	q := r.URL.Query()
	actor, err := s.actor(r, &RemoteActor{Type: q.Get("actor[type]"), ID: q.Get("actor[id]")})
	if err != nil {
		return web.Fail(err)
	}
	query := OpenedBy(actor).WhereEq("app_key", apiApp(r))
	if status := q.Get("status"); status != "" {
		query = query.WhereEq("status", status)
	}
	if priority := q.Get("priority"); priority != "" {
		query = query.WhereEq("priority", priority)
	}
	page, _ := strconv.Atoi(q.Get("page"))
	perPage, _ := strconv.Atoi(q.Get("per_page"))
	page, perPage = max(page, 1), min(cmp.Or(max(perPage, 0), 15), 100)
	total, err := query.Count(r)
	if err != nil {
		return web.Fail(err)
	}
	tickets, err := query.OrderByDesc("id").ForPage(page, perPage).Get(r)
	if err != nil {
		return web.Fail(err)
	}
	list := make([]map[string]any, len(tickets))
	for i, t := range tickets {
		list[i] = ticketResource(t)
	}
	return web.JSON(map[string]any{"data": list, "meta": map[string]int{"current_page": page, "per_page": perPage,
		"total": total, "last_page": max((total+perPage-1)/perPage, 1)}})
}

func (s *ServiceDesk) apiUpdate(r *web.Request) *web.Response {
	var in struct {
		Title       *string         `json:"title"`
		Description *string         `json:"description"`
		Priority    *string         `json:"priority"`
		CategoryID  json.RawMessage `json:"category_id"`
		Actor       *RemoteActor    `json:"actor"`
	}
	if err := decode(r, &in); err != nil {
		return web.Fail(err)
	}
	actor, err := s.actor(r, in.Actor)
	if err != nil {
		return web.Fail(err)
	}
	t, err := s.ticketOf(r)
	if err != nil {
		return web.Fail(err)
	}
	values := db.Values{}
	if in.Title != nil {
		if strings.TrimSpace(*in.Title) == "" || len(*in.Title) > 255 {
			return web.Fail(invalid("The title must have 1 to 255 characters."))
		}
		values["title"] = *in.Title
	}
	if in.Description != nil {
		values["description"] = *in.Description
	}
	if len(in.CategoryID) > 0 {
		var category *int64
		if err := json.Unmarshal(in.CategoryID, &category); err != nil {
			return web.Fail(invalid("The category_id must be an integer."))
		}
		values["category_id"] = category
	}
	if len(values) > 0 {
		if err := model.Update(r, &t, values); err != nil {
			return web.Fail(err)
		}
	}
	if in.Priority != nil {
		if !slices.Contains(Priorities, TicketPriority(*in.Priority)) {
			return web.Fail(invalid("Unknown priority `%s`.", *in.Priority))
		}
		if err := t.ChangePriority(r, TicketPriority(*in.Priority), &actor); err != nil {
			return web.Fail(err)
		}
	}
	return data(ticketResource(t))
}

// apiChangeStatus allows the two self-service moves, close and reopen; ChangeStatus still checks
// the actor may make them.
func (s *ServiceDesk) apiChangeStatus(r *web.Request) *web.Response {
	var in struct {
		Status string       `json:"status"`
		Actor  *RemoteActor `json:"actor"`
	}
	if err := decode(r, &in); err != nil {
		return web.Fail(err)
	}
	actor, err := s.actor(r, in.Actor)
	if err != nil {
		return web.Fail(err)
	}
	if in.Status != string(Open) && in.Status != string(Closed) {
		return web.Fail(invalid("The status must be open or closed."))
	}
	t, err := s.ticketOf(r)
	if err != nil {
		return web.Fail(err)
	}
	if err := t.ChangeStatus(r, TicketStatus(in.Status), &actor); err != nil {
		return web.Fail(err)
	}
	return data(ticketResource(t))
}

// apiComment always adds a public reply: internal notes are unreachable from a satellite.
func (s *ServiceDesk) apiComment(r *web.Request) *web.Response {
	var in struct {
		Body  string       `json:"body"`
		Actor *RemoteActor `json:"actor"`
	}
	if err := decode(r, &in); err != nil {
		return web.Fail(err)
	}
	actor, err := s.actor(r, in.Actor)
	if err != nil {
		return web.Fail(err)
	}
	if strings.TrimSpace(in.Body) == "" {
		return web.Fail(invalid("The body field is required."))
	}
	t, err := s.ticketOf(r)
	if err != nil {
		return web.Fail(err)
	}
	c, err := t.Reply(r, actor, in.Body)
	if err != nil {
		return web.Fail(err)
	}
	return data(map[string]any{"uuid": c.UUID, "body": c.Body, "author_name": nonEmpty(actor.Name),
		"author_email": nonEmpty(actor.Email), "created_at": iso(&c.CreatedAt)}).WithStatus(http.StatusCreated)
}

func (s *ServiceDesk) apiAttach(r *web.Request) *web.Response {
	var in struct {
		FileName string       `json:"file_name"`
		MimeType string       `json:"mime_type"`
		Contents []byte       `json:"contents"` // base64
		Actor    *RemoteActor `json:"actor"`
	}
	if err := decode(r, &in); err != nil {
		return web.Fail(err)
	}
	actor, err := s.actor(r, in.Actor)
	if err != nil {
		return web.Fail(err)
	}
	if in.FileName == "" || len(in.Contents) == 0 {
		return web.Fail(invalid("file_name and base64 contents are required."))
	}
	if maxKB := s.config.MaxInlineAttachmentKB; (len(in.Contents)+1023)/1024 > maxKB {
		return web.Fail(invalid("The contents must not exceed %d KB decoded.", maxKB))
	}
	t, err := s.ticketOf(r)
	if err != nil {
		return web.Fail(err)
	}
	a, err := t.Attach(r, actor, in.FileName, in.Contents, nil)
	if err != nil {
		return web.Fail(err)
	}
	return data(attachmentResource(a)).WithStatus(http.StatusCreated)
}

func (s *ServiceDesk) apiAttachments(r *web.Request) *web.Response {
	t, err := s.ticketOf(r)
	if err != nil {
		return web.Fail(err)
	}
	list, err := t.Attachments(r)
	if err != nil {
		return web.Fail(err)
	}
	out := make([]map[string]any, len(list))
	for i, a := range list {
		out[i] = attachmentResource(a)
	}
	return data(out)
}

func (s *ServiceDesk) apiAttachment(r *web.Request) *web.Response {
	t, err := s.ticketOf(r)
	if err != nil {
		return web.Fail(err)
	}
	a, err := model.Query[TicketAttachment]().WhereEq("ticket_id", t.ID).WhereEq("uuid", r.PathValue("attachment")).First(r)
	if db.IsNotFound(err) {
		return web.Fail(&web.Error{Status: http.StatusNotFound, Message: "Attachment not found."})
	} else if err != nil {
		return web.Fail(err)
	}
	contents, err := a.Contents(r)
	if err != nil {
		return web.Fail(err)
	}
	resource := attachmentResource(a)
	resource["contents"] = contents // base64 in JSON
	return data(resource)
}

// apiDepartments and apiCategories are the create-form taxonomy: the same for every app.
func (s *ServiceDesk) apiDepartments(r *web.Request) *web.Response {
	list, err := ActiveDepartments().Get(r)
	if err != nil {
		return web.Fail(err)
	}
	out := make([]map[string]any, len(list))
	for i, d := range list {
		out[i] = map[string]any{"id": d.ID, "name": d.Name, "slug": d.Slug}
	}
	return data(out)
}

func (s *ServiceDesk) apiCategories(r *web.Request) *web.Response {
	id, err := r.PathInt("department")
	if err != nil {
		return web.Fail(err)
	}
	d, err := ActiveDepartments().WhereEq("id", id).First(r)
	if db.IsNotFound(err) {
		return web.Fail(&web.Error{Status: http.StatusNotFound, Message: "Department not found."})
	} else if err != nil {
		return web.Fail(err)
	}
	list, err := d.Categories(r)
	if err != nil {
		return web.Fail(err)
	}
	out := []map[string]any{}
	for _, c := range list {
		if c.IsActive {
			out = append(out, map[string]any{"id": c.ID, "name": c.Name, "slug": c.Slug})
		}
	}
	return data(out)
}
