package servicedesk_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"

	sd "github.com/jeffersongoncalves/laravel-go-service-desk"
)

func newApp(t *testing.T) *laraveltest.Client {
	t.Helper()
	return laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{sd.New()},
	}, laraveltest.Env(map[string]string{
		"DATABASE_URL":         "sqlite::memory:",
		"SERVICE_DESK_APP_KEY": "intranet",
	}), laraveltest.RefreshDatabase)
}

var (
	ada = sd.NewActor("User", 1).Named("Ada", "ada@acme.com")
	bob = sd.NewActor("Operator", 7).Named("Bob", "")
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func policy(t *testing.T, ctx context.Context, name string, conditions *sd.SLAConditions, minutes int) sd.SLAPolicy {
	t.Helper()
	p := sd.SLAPolicy{Name: name, IsActive: true}
	if conditions != nil {
		j := db.NewJSON(*conditions)
		p.Conditions = &j
	}
	must(t, model.Create(ctx, &p))
	for _, priority := range sd.Priorities {
		first, next, resolution := minutes, minutes*2, minutes*4
		_, err := p.SetTarget(ctx, priority, &first, &next, &resolution)
		must(t, err)
	}
	return p
}

func TestATicketGoesThroughItsLife(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	events := eventtest.New(client)

	it, err := sd.MakeDepartment(ctx, "IT Support", "")
	must(t, err)
	must(t, it.AddOperator(ctx, bob, "agent"))

	general := policy(t, ctx, "General", nil, 600)
	must(t, model.Update(ctx, &general, db.Values{"sort_order": 2}))
	urgent := policy(t, ctx, "High in IT", &sd.SLAConditions{DepartmentIDs: []int64{it.ID}, Priorities: []string{"high"}}, 60)

	ticket, err := sd.OpenTicket(ctx, ada, sd.NewTicket{DepartmentID: it.ID, Title: "VPN down", Description: "Can't connect", Priority: sd.High})
	must(t, err)
	if ticket.ReferenceNumber != fmt.Sprintf("SD-%05d", ticket.ID) || ticket.AppKey == nil || *ticket.AppKey != "intranet" {
		t.Errorf("ticket = %s %v", ticket.ReferenceNumber, ticket.AppKey)
	}
	if ticket.SLAPolicyID == nil || *ticket.SLAPolicyID != urgent.ID {
		t.Errorf("policy = %v, want the first matching %d", ticket.SLAPolicyID, urgent.ID)
	}
	sla, err := ticket.SLA(ctx)
	must(t, err)
	if d := sla.FirstResponseDueAt.Sub(sla.CreatedAt) - time.Hour; d < -2*time.Second || d > 2*time.Second {
		t.Errorf("first response due after %s", sla.FirstResponseDueAt.Sub(sla.CreatedAt))
	}
	events.AssertDispatched[sd.SLAApplied]()

	// Requesters can't move their ticket along; only close or reopen it.
	if err := ticket.ChangeStatus(ctx, sd.InProgress, &ada); err == nil {
		t.Error("requester moved the ticket to in progress")
	}

	_, err = ticket.Reply(ctx, ada, "Any news?")
	must(t, err)
	if sla, _ := ticket.SLA(ctx); sla.FirstRespondedAt != nil {
		t.Error("requester reply is a first response")
	}
	_, err = ticket.Note(ctx, bob, "Checking the gateway")
	must(t, err)
	_, err = ticket.Reply(ctx, bob, "Restarted it")
	must(t, err)
	if sla, _ := ticket.SLA(ctx); sla.FirstRespondedAt == nil {
		t.Error("operator reply is not the first response")
	}
	if public, _ := ticket.Comments(ctx, false); len(public) != 2 {
		t.Errorf("public comments = %d", len(public))
	}

	// On hold pauses the clocks; leaving it clears the pause.
	must(t, ticket.ChangeStatus(ctx, sd.OnHold, &bob))
	if sla, _ := ticket.SLA(ctx); sla.PausedAt == nil {
		t.Error("on hold did not pause")
	}
	must(t, ticket.ChangeStatus(ctx, sd.InProgress, &bob))
	if sla, _ := ticket.SLA(ctx); sla.PausedAt != nil {
		t.Error("in progress did not resume")
	}
	must(t, ticket.ChangeStatus(ctx, sd.Resolved, &bob))
	if sla, _ := ticket.SLA(ctx); sla.ResolvedAt == nil {
		t.Error("resolved_at not set")
	}

	must(t, ticket.Close(ctx, &ada))
	must(t, ticket.Reopen(ctx, &ada))
	events.AssertDispatched[sd.TicketReopened]()

	vpn, err := sd.MakeTag(ctx, "VPN", "#FF5733")
	must(t, err)
	network, err := sd.MakeTag(ctx, "Network", "")
	must(t, err)
	must(t, ticket.SyncTags(ctx, []int64{vpn.ID, network.ID}, &bob))
	must(t, ticket.SyncTags(ctx, []int64{vpn.ID}, &bob))
	must(t, ticket.SyncTags(ctx, []int64{vpn.ID}, &bob))
	if tags, _ := ticket.Tags(ctx); len(tags) != 1 {
		t.Errorf("tags = %d", len(tags))
	}
	events.AssertDispatchedTimes[sd.TicketTagsChanged](2)

	history, err := ticket.History(ctx)
	must(t, err)
	var actions []string
	for _, h := range history {
		actions = append(actions, h.Action)
	}
	for _, action := range []sd.HistoryAction{sd.ActionCreated, sd.ActionSLAApplied, sd.ActionCommentAdded, sd.ActionStatusChanged,
		sd.ActionClosed, sd.ActionReopened, sd.ActionTagsChanged} {
		if !slices.Contains(actions, string(action)) {
			t.Errorf("%s not logged: %v", action, actions)
		}
	}
	if n, err := sd.SearchTickets("VPN").Count(ctx); err != nil || n != 1 {
		t.Errorf("search VPN = %d, %v", n, err)
	}
	if n, err := sd.SearchTickets("100%").Count(ctx); err != nil || n != 0 {
		t.Errorf("search 100%% = %d, %v", n, err)
	}
}

func TestBreachesAreFlaggedOnceAndNearBreachesWarn(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	events := eventtest.New(client)
	it, err := sd.MakeDepartment(ctx, "IT", "")
	must(t, err)
	policy(t, ctx, "General", nil, 30)
	ticket, err := sd.OpenTicket(ctx, ada, sd.NewTicket{DepartmentID: it.ID, Title: "Down", Description: "Site is down"})
	must(t, err)
	sla, err := ticket.SLA(ctx)
	must(t, err)
	now := time.Now()
	must(t, model.Update(ctx, sla, db.Values{"first_response_due_at": now.Add(-time.Minute),
		"next_response_due_at": now.Add(10 * time.Minute), "resolution_due_at": now.Add(2 * time.Hour)}))

	if b, err := sd.CheckBreaches(ctx, true); err != nil || len(b) != 1 {
		t.Fatalf("dry run = %d, %v", len(b), err)
	}
	breaches, err := sd.CheckBreaches(ctx, false)
	must(t, err)
	if len(breaches) != 1 || breaches[0].Kind != sd.BreachFirstResponse {
		t.Errorf("breaches = %+v", breaches)
	}
	if b, _ := sd.CheckBreaches(ctx, false); len(b) != 0 {
		t.Errorf("flagged twice: %d", len(b))
	}
	events.AssertDispatchedTimes[sd.SLABreached](1)

	near, err := sd.CheckNearBreaches(ctx, 30, false)
	must(t, err)
	if len(near) != 1 || near[0].Kind != sd.BreachNextResponse || near[0].MinutesRemaining < 9 || near[0].MinutesRemaining > 10 {
		t.Errorf("near = %+v", near)
	}
	events.AssertDispatched[sd.SLANearBreach]()

	must(t, ticket.ChangeStatus(ctx, sd.Resolved, nil))
	if near, _ := sd.CheckNearBreaches(ctx, 30, true); len(near) != 0 {
		t.Errorf("resolved tickets warn: %d", len(near))
	}
	time.Sleep(1100 * time.Millisecond)
	closed, err := sd.CloseStale(ctx, 0, sd.Resolved, false)
	must(t, err)
	if len(closed) != 1 || closed[0].CurrentStatus() != sd.Closed {
		t.Errorf("closed = %+v", closed)
	}
}

func TestServiceRequestsValidateOpenTicketsAndGoThroughApproval(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	events := eventtest.New(client)
	it, err := sd.MakeDepartment(ctx, "IT", "")
	must(t, err)
	hardware, err := sd.MakeServiceCategory(ctx, "Hardware", nil, sd.VisibilityPublic)
	must(t, err)
	_, err = sd.MakeServiceCategory(ctx, "Secret", nil, sd.VisibilityInternal)
	must(t, err)
	if n, _ := sd.VisibleServiceCategories(false).Count(ctx); n != 1 {
		t.Errorf("public categories = %d", n)
	}
	if n, _ := sd.VisibleServiceCategories(true).Count(ctx); n != 2 {
		t.Errorf("internal categories = %d", n)
	}

	laptop, err := sd.MakeService(ctx, sd.NewService{CategoryID: hardware.ID, Name: "New Laptop", DepartmentID: &it.ID,
		RequiresApproval: true, DefaultPriority: sd.High})
	must(t, err)
	_, err = laptop.AddField(ctx, sd.NewFormField{Name: "model", Label: "Model", Type: sd.FieldSelect, Required: true, Options: []string{"Air", "Pro"}})
	must(t, err)
	_, err = laptop.AddField(ctx, sd.NewFormField{Name: "cc", Label: "CC", Type: sd.FieldEmail})
	must(t, err)
	if services, _ := hardware.Services(ctx); len(services) != 1 {
		t.Errorf("services = %d", len(services))
	}

	_, err = sd.SubmitRequest(ctx, laptop, ada, map[string]any{"model": "Max", "cc": "nope"}, "")
	if err == nil || !strings.Contains(err.Error(), "Model is invalid") || !strings.Contains(err.Error(), "CC is invalid") {
		t.Errorf("bad form = %v", err)
	}
	if _, err := sd.SubmitRequest(ctx, laptop, ada, map[string]any{}, ""); err == nil {
		t.Error("missing required field accepted")
	}

	request, err := sd.SubmitRequest(ctx, laptop, ada, map[string]any{"model": "Pro"}, "For the new hire")
	must(t, err)
	if request.CurrentStatus() != sd.RequestPending {
		t.Errorf("status = %s", request.Status)
	}
	ticket, err := request.Ticket(ctx)
	must(t, err)
	if ticket == nil || ticket.Source != "service_request" || ticket.CurrentPriority() != sd.High || ticket.Description != "For the new hire" {
		t.Errorf("ticket = %+v", ticket)
	}
	events.AssertDispatched[sd.ServiceRequestCreated]()
	events.AssertDispatchedTimes[sd.ApprovalRequested](1)

	// Two steps: approving the first requests the second; the last approves the request.
	_, err = request.AddApprovalStep(ctx, 2)
	must(t, err)
	events.AssertDispatchedTimes[sd.ApprovalRequested](1)
	first, err := request.NextPendingApproval(ctx)
	must(t, err)
	request, err = first.Decide(ctx, bob, true, "ok")
	must(t, err)
	if request.CurrentStatus() != sd.RequestPending {
		t.Errorf("after first step = %s", request.Status)
	}
	events.AssertDispatchedTimes[sd.ApprovalRequested](2)
	if _, err := first.Decide(ctx, bob, true, ""); err == nil {
		t.Error("decided twice")
	}
	second, err := request.NextPendingApproval(ctx)
	must(t, err)
	request, err = second.Decide(ctx, bob, true, "")
	must(t, err)
	if request.CurrentStatus() != sd.RequestApproved {
		t.Errorf("after last step = %s", request.Status)
	}
	events.AssertDispatchedTimes[sd.ApprovalDecisionMade](2)

	other, err := sd.SubmitRequest(ctx, laptop, ada, map[string]any{"model": "Air"}, "")
	must(t, err)
	step, err := other.NextPendingApproval(ctx)
	must(t, err)
	other, err = step.Decide(ctx, bob, false, "budget")
	must(t, err)
	if other.CurrentStatus() != sd.RequestRejected {
		t.Errorf("rejected = %s", other.Status)
	}
	if n, _ := sd.RequestedBy(ada).Count(ctx); n != 2 {
		t.Errorf("requested by ada = %d", n)
	}
}

func TestKnowledgeBaseArticlesAreVersionedSearchedAndSuggested(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	events := eventtest.New(client)
	category, err := sd.MakeKBCategory(ctx, "Network", nil, sd.VisibilityPublic)
	must(t, err)
	article, err := sd.WriteArticle(ctx, sd.NewArticle{CategoryID: category.ID, Title: "Reset your VPN", Content: "Open the client and..."}, bob)
	must(t, err)
	twin, err := sd.WriteArticle(ctx, sd.NewArticle{CategoryID: category.ID, Title: "Reset your VPN", Content: "Draft"}, bob)
	must(t, err)
	if twin.Slug != "reset-your-vpn-2" {
		t.Errorf("twin slug = %s", twin.Slug)
	}
	runbook, err := sd.WriteArticle(ctx, sd.NewArticle{CategoryID: category.ID, Title: "VPN gateway runbook", Content: "ssh to...",
		Visibility: sd.VisibilityInternal}, bob)
	must(t, err)
	must(t, runbook.Publish(ctx))

	must(t, article.Revise(ctx, sd.ArticleChanges{Content: "Open the VPN client, then..."}, bob, "clearer"))
	if versions, _ := article.Versions(ctx); article.CurrentVersion != 2 || len(versions) != 2 {
		t.Errorf("version %d, %d versions", article.CurrentVersion, len(versions))
	}
	if found, _ := sd.SearchArticles(ctx, "VPN", false, 10); len(found) != 0 {
		t.Errorf("drafts found: %d", len(found))
	}

	must(t, article.Publish(ctx))
	if article.CurrentStatus() != sd.ArticleStatusPublished {
		t.Errorf("status = %s", article.Status)
	}
	must(t, article.RecordView(ctx))
	if found, _ := sd.SearchArticles(ctx, "vpn", false, 10); len(found) != 1 {
		t.Errorf("public search = %d", len(found))
	}
	if found, _ := sd.SearchArticles(ctx, "VPN", true, 10); len(found) != 2 {
		t.Errorf("internal search = %d", len(found))
	}

	_, err = article.Feedback(ctx, true, &ada, "", "10.0.0.1")
	must(t, err)
	_, err = article.Feedback(ctx, false, nil, "outdated", "")
	must(t, err)
	if article.HelpfulCount != 1 || article.NotHelpfulCount != 1 {
		t.Errorf("feedback = %d/%d", article.HelpfulCount, article.NotHelpfulCount)
	}
	events.AssertDispatchedTimes[sd.ArticleFeedbackReceived](2)

	it, err := sd.MakeDepartment(ctx, "IT", "")
	must(t, err)
	ticket, err := sd.OpenTicket(ctx, ada, sd.NewTicket{DepartmentID: it.ID, Title: "VPN", Description: "Broken"})
	must(t, err)
	if ids, err := ticket.UpdateSuggestedArticles(ctx); err != nil || !slices.Equal(ids, []int64{article.ID}) {
		t.Errorf("suggested = %v, %v", ids, err)
	}
	must(t, article.LinkTicket(ctx, &ticket))
	must(t, article.LinkTicket(ctx, &ticket))
	if linked, _ := ticket.LinkedArticles(ctx); len(linked) != 1 {
		t.Errorf("linked = %d", len(linked))
	}
}

func TestBusinessMinutesSkipClosedHoursAndHolidays(t *testing.T) {
	var week []sd.BusinessHoursTimeSlot
	for day := 1; day <= 5; day++ {
		week = append(week, sd.BusinessHoursTimeSlot{DayOfWeek: day, StartTime: "09:00", EndTime: "18:00"})
	}
	// 2024-01-08 (Monday) is a holiday; 2024-12-25 recurs from a 2020 date.
	calendar, err := sd.NewBusinessCalendar("UTC", week, []sd.Holiday{
		{Date: date.Date{Year: 2024, Month: time.January, Day: 8}},
		{Date: date.Date{Year: 2020, Month: time.December, Day: 25}, IsRecurring: true},
	})
	must(t, err)
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	// Friday 17:00: one hour left, Monday is off, the second hour is Tuesday 09:00-10:00.
	friday := at("2024-01-05T17:00:00Z")
	if got, err := calendar.DueDate(friday, 120); err != nil || !got.Equal(at("2024-01-09T10:00:00Z")) {
		t.Errorf("due = %s, %v", got, err)
	}
	if !calendar.IsHoliday(date.Date{Year: 2024, Month: time.December, Day: 25}) {
		t.Error("recurring holiday missed")
	}
	if !calendar.IsBusinessHour(at("2024-01-09T12:00:00Z")) || calendar.IsBusinessHour(at("2024-01-08T12:00:00Z")) {
		t.Error("business hours wrong")
	}

	wall, err := sd.NewBusinessCalendar("UTC", nil, nil)
	must(t, err)
	if got, _ := wall.DueDate(friday, 120); !got.Equal(at("2024-01-05T19:00:00Z")) {
		t.Errorf("wall clock due = %s", got)
	}
	if _, err := sd.NewBusinessCalendar("Mars/Olympus", nil, nil); err == nil {
		t.Error("unknown timezone accepted")
	}
}
