package servicedesk_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/eventtest"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/webtest"

	sd "github.com/jeffersongoncalves/laravel-go-service-desk"
)

const portalSecret = "portal-secret"

func newCentral(t *testing.T) *laraveltest.Client {
	t.Helper()
	return laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{sd.New(func(c *sd.Config) {
			c.APIClients = map[string]sd.APIClient{"portal": {Secrets: []string{"new-secret", portalSecret}, ActorTypes: []string{"PortalUser"}}}
			c.EscalationHandlers = map[string]sd.EscalationHandler{"page": func(ctx context.Context, _ sd.EscalationRule, t *sd.Ticket) error {
				_, err := t.SystemComment(ctx, "Paged the on-call.")
				return err
			}}
			c.CannedVariables = map[string]sd.CannedVariable{
				"order.number":  func(context.Context, sd.Ticket, *sd.Actor) (string, error) { return "#42", nil },
				"ticket.status": func(context.Context, sd.Ticket, *sd.Actor) (string, error) { return "Open (custom)", nil },
			}
			c.APIURL, c.APIAppKey, c.APISecret = "https://desk.example.com/service-desk/api", "portal", portalSecret
		})},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:", "SERVICE_DESK_APP_KEY": "central"}),
		laraveltest.RefreshDatabase, laraveltest.FakeDisk("local"))
}

var nonces int

type signedOpts struct {
	app, secret, nonce string
	at                 time.Time
}

func call(t *testing.T, client *laraveltest.Client, method, path string, payload any, opts ...signedOpts) *webtest.Response {
	t.Helper()
	o := signedOpts{app: "portal", secret: portalSecret, at: time.Now()}
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.nonce == "" {
		nonces++
		o.nonce = strings.Repeat("0", 32-len(strconv.Itoa(nonces))) + strconv.Itoa(nonces)
	}
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		must(t, err)
	}
	req := httptest.NewRequest(method, "/service-desk/api"+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ts := strconv.FormatInt(o.at.Unix(), 10)
	req.Header.Set(sd.HeaderApp, o.app)
	req.Header.Set(sd.HeaderTimestamp, ts)
	req.Header.Set(sd.HeaderNonce, o.nonce)
	req.Header.Set(sd.HeaderSignature, sd.Signature(o.secret, o.app, method, req.URL.RequestURI(), ts, o.nonce, body))
	return client.Do(req)
}

var portalUser = map[string]any{"type": "PortalUser", "id": "9", "name": "Pat", "email": "pat@portal.test"}

func decodeData[T any](t *testing.T, res *webtest.Response) T {
	t.Helper()
	var e struct{ Data T }
	must(t, json.Unmarshal([]byte(res.Body), &e))
	return e.Data
}

func TestTheSignedAPIServesTheCallingAppsTickets(t *testing.T) {
	client := newCentral(t)
	ctx := client.Context()
	support, err := sd.MakeDepartment(ctx, "Support", "")
	must(t, err)
	_, err = sd.MakeCategory(ctx, support.ID, "Billing", nil)
	must(t, err)

	created := decodeData[sd.RemoteTicket](t, call(t, client, "POST", "/tickets", map[string]any{"department_id": support.ID,
		"title": "Printer", "description": "Jammed", "priority": "high", "actor": portalUser}).AssertCreated())
	if created.Priority != "high" || deref(created.RequesterName) != "Pat" || created.ReferenceNumber == "" {
		t.Fatalf("created = %+v", created)
	}
	ticket, err := sd.FindByUUID(ctx, created.UUID)
	must(t, err)
	if deref(ticket.AppKey) != "portal" || ticket.UserType != "PortalUser" || ticket.UserID != "9" {
		t.Errorf("stored = %+v", ticket)
	}

	call(t, client, "GET", "/tickets/"+created.UUID, nil).AssertOK()
	call(t, client, "GET", "/tickets/by-reference?reference="+created.ReferenceNumber, nil).AssertOK()
	other, err := sd.OpenTicket(ctx, ada, sd.NewTicket{DepartmentID: support.ID, Title: "Central", Description: "x"})
	must(t, err)
	call(t, client, "GET", "/tickets/"+other.UUID, nil).AssertNotFound()
	call(t, client, "GET", "/tickets/by-reference?reference="+other.ReferenceNumber, nil).AssertNotFound()

	list := call(t, client, "GET", "/tickets?"+url.Values{"actor[type]": {"PortalUser"}, "actor[id]": {"9"}}.Encode(), nil).AssertOK()
	if tickets := decodeData[[]sd.RemoteTicket](t, list); len(tickets) != 1 || tickets[0].UUID != created.UUID {
		t.Errorf("list = %s", list.Body)
	}

	updated := decodeData[sd.RemoteTicket](t, call(t, client, "PATCH", "/tickets/"+created.UUID,
		map[string]any{"title": "Printer on fire", "priority": "urgent", "actor": portalUser}).AssertOK())
	if updated.Title != "Printer on fire" || updated.Priority != "urgent" {
		t.Errorf("updated = %+v", updated)
	}
	call(t, client, "POST", "/tickets/"+created.UUID+"/comments", map[string]any{"body": "Any news?", "actor": portalUser}).AssertCreated()
	call(t, client, "POST", "/tickets/"+created.UUID+"/status", map[string]any{"status": "in_progress", "actor": portalUser}).AssertUnprocessable()
	closed := decodeData[sd.RemoteTicket](t, call(t, client, "POST", "/tickets/"+created.UUID+"/status", map[string]any{"status": "closed", "actor": portalUser}).AssertOK())
	if closed.Status != "closed" {
		t.Errorf("status = %s", closed.Status)
	}

	file := decodeData[sd.RemoteAttachment](t, call(t, client, "POST", "/tickets/"+created.UUID+"/attachments",
		map[string]any{"file_name": "log.txt", "mime_type": "text/plain", "contents": base64.StdEncoding.EncodeToString([]byte("hello")), "actor": portalUser}).AssertCreated())
	files := decodeData[[]sd.RemoteAttachment](t, call(t, client, "GET", "/tickets/"+created.UUID+"/attachments", nil).AssertOK())
	got := decodeData[sd.RemoteAttachment](t, call(t, client, "GET", "/tickets/"+created.UUID+"/attachments/"+file.UUID, nil).AssertOK())
	if len(files) != 1 || files[0].Contents != nil || string(got.Contents) != "hello" {
		t.Errorf("files = %+v, download = %q", files, got.Contents)
	}

	departments := decodeData[[]sd.RemoteOption](t, call(t, client, "GET", "/departments", nil).AssertOK())
	categories := decodeData[[]sd.RemoteOption](t, call(t, client, "GET", "/departments/"+strconv.FormatInt(support.ID, 10)+"/categories", nil).AssertOK())
	if len(departments) != 1 || len(categories) != 1 || categories[0].Name != "Billing" {
		t.Errorf("taxonomy = %+v %+v", departments, categories)
	}
}

func TestTheSignedAPIRejectsBadRequests(t *testing.T) {
	client := newCentral(t)
	call(t, client, "GET", "/departments", nil, signedOpts{app: "portal", secret: "wrong", at: time.Now()}).AssertUnauthorized()
	call(t, client, "GET", "/departments", nil, signedOpts{app: "nobody", secret: portalSecret, at: time.Now()}).AssertUnauthorized()
	call(t, client, "GET", "/departments", nil, signedOpts{app: "portal", secret: portalSecret, at: time.Now().Add(-10 * time.Minute)}).AssertUnauthorized()
	// The rotated (new) secret works too; a nonce is accepted once.
	replay := signedOpts{app: "portal", secret: "new-secret", nonce: strings.Repeat("ab", 16), at: time.Now()}
	call(t, client, "GET", "/departments", nil, replay).AssertOK()
	call(t, client, "GET", "/departments", nil, replay).AssertUnauthorized()

	intruder := map[string]any{"type": "Admin", "id": "1"}
	call(t, client, "POST", "/tickets", map[string]any{"department_id": 1, "title": "x", "description": "y", "actor": intruder}).AssertUnprocessable()
}

func TestTheRemoteClientSignsItsRequests(t *testing.T) {
	client := newCentral(t)
	ctx := client.Context()
	fake := httpclienttest.New(client).
		Respond("desk.example.com/service-desk/api/tickets/missing", httpclienttest.JSON(map[string]string{"message": "Ticket not found."}).WithStatus(404)).
		Respond("desk.example.com/*", httpclienttest.JSON(map[string]any{"data": map[string]any{"uuid": "u-1", "status": "open"}}))
	remote := sd.RemoteFrom(ctx)

	ticket, err := remote.OpenTicket(ctx, sd.NewActor("PortalUser", 9).Named("Pat", ""), sd.NewRemoteTicket{DepartmentID: 1, Title: "x", Description: "y"})
	must(t, err)
	if ticket.UUID != "u-1" {
		t.Errorf("ticket = %+v", ticket)
	}
	fake.AssertSent(func(r *httpclienttest.Request) bool {
		u, _ := url.Parse(r.URL)
		want := sd.Signature(portalSecret, "portal", "POST", u.RequestURI(), r.Header.Get(sd.HeaderTimestamp), r.Header.Get(sd.HeaderNonce), r.Body)
		return r.Method == "POST" && u.Path == "/service-desk/api/tickets" && r.Header.Get(sd.HeaderSignature) == want &&
			strings.Contains(string(r.Body), `"actor":{"type":"PortalUser","id":"9","name":"Pat"}`)
	})

	_, err = remote.Ticket(ctx, "missing")
	var apiErr *sd.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 404 {
		t.Errorf("err = %v", err)
	}
	if _, err := remote.ChangeStatus(ctx, sd.NewActor("PortalUser", 9), "u-1", sd.InProgress); err == nil {
		t.Error("in_progress was sent")
	}
	fake.AssertSentCount(2)
}

func TestCannedResponsesRender(t *testing.T) {
	client := newCentral(t)
	ctx := client.Context()
	support, err := sd.MakeDepartment(ctx, "Support", "")
	must(t, err)
	sales, err := sd.MakeDepartment(ctx, "Sales", "")
	must(t, err)
	for _, c := range []sd.CannedResponse{
		{Title: "B global", Body: "{{ticket.reference}} {{ ticket.title }} for {{requester.name}} <{{requester.email}}> by {{operator.name}}: {{ticket.status}}, order {{order.number}}, {{nope}}", IsActive: true},
		{Title: "A support", DepartmentID: &support.ID, IsActive: true},
		{Title: "Sales", DepartmentID: &sales.ID, IsActive: true},
		{Title: "Off", IsActive: false},
	} {
		must(t, model.Create(ctx, &c))
	}
	list, err := sd.CannedResponses(&support.ID).Get(ctx)
	must(t, err)
	if len(list) != 2 || list[0].Title != "A support" {
		t.Fatalf("list = %+v", list)
	}
	ticket, err := sd.OpenTicket(ctx, ada, sd.NewTicket{DepartmentID: support.ID, Title: "Help", Description: "x"})
	must(t, err)
	got, err := list[1].Render(ctx, ticket, &bob)
	must(t, err)
	if want := ticket.ReferenceNumber + " Help for Ada <ada@acme.com> by Bob: Open (custom), order #42, {{nope}}"; got != want {
		t.Errorf("render = %q, want %q", got, want)
	}
}

func TestEscalationRulesFireOnce(t *testing.T) {
	client := newCentral(t)
	ctx := client.Context()
	events := eventtest.New(client, eventtest.Only(sd.EscalationTriggered{}))
	support, err := sd.MakeDepartment(ctx, "Support", "")
	must(t, err)
	p := policy(t, ctx, "Default", nil, 60)
	rules := []sd.EscalationRule{
		{SLAPolicyID: p.ID, BreachType: "first_response", TriggerType: "before", MinutesBefore: 90, Action: "change_priority",
			ActionConfig: ptr(db.NewJSON(map[string]any{"priority": "urgent"})), IsActive: true},
		{SLAPolicyID: p.ID, BreachType: "first_response", TriggerType: "before", MinutesBefore: 90, Action: "custom",
			ActionConfig: ptr(db.NewJSON(map[string]any{"handler": "page"})), IsActive: true, SortOrder: 1},
		{SLAPolicyID: p.ID, BreachType: "resolution", TriggerType: "after", Action: "reassign",
			ActionConfig: ptr(db.NewJSON(map[string]any{"assign_to_type": "Operator", "assign_to_id": 7})), IsActive: true},
		{SLAPolicyID: p.ID, BreachType: "first_response", TriggerType: "before", MinutesBefore: 90, Action: "notify", IsActive: false},
	}
	for i := range rules {
		must(t, model.Create(ctx, &rules[i]))
	}
	ticket, err := sd.OpenTicket(ctx, ada, sd.NewTicket{DepartmentID: support.ID, Title: "Down", Description: "x"})
	must(t, err)

	fired, err := sd.ProcessEscalations(ctx)
	must(t, err)
	again, err := sd.ProcessEscalations(ctx)
	must(t, err)
	if fired != 2 || again != 0 {
		t.Fatalf("fired = %d, then %d", fired, again)
	}
	must(t, model.Refresh(ctx, &ticket))
	comments, err := ticket.Comments(ctx, true)
	must(t, err)
	if ticket.Priority != "urgent" || ticket.AssignedToID != nil || len(comments) != 1 {
		t.Errorf("ticket = %+v, comments = %+v", ticket, comments)
	}
	events.AssertDispatchedTimes[sd.EscalationTriggered](2)
}

func ptr[T any](v T) *T { return &v }
