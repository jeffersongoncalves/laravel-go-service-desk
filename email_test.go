package servicedesk_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/eventtest"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/queuetest"
	"go.laravel.com/webtest"

	sd "github.com/jeffersongoncalves/laravel-go-service-desk"
)

const resendKey = "resend-signing-key"

func newMailApp(t *testing.T) *laraveltest.Client {
	t.Helper()
	return laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{sd.New(func(c *sd.Config) {
			c.ResolveRequester = func(_ context.Context, email, _ string) (*sd.Actor, error) {
				if email != "sender@example.com" {
					return nil, nil
				}
				a := sd.NewActor("User", 1).Named("Sender", email)
				return &a, nil
			}
			c.CannedVariables = map[string]sd.CannedVariable{
				"order.number":  func(context.Context, sd.Ticket, *sd.Actor) (string, error) { return "#42", nil },
				"operator.name": func(context.Context, sd.Ticket, *sd.Actor) (string, error) { return "Override", nil },
			}
		})},
	}, laraveltest.Env(map[string]string{
		"DATABASE_URL":                           "sqlite::memory:",
		"SERVICE_DESK_MAILGUN_SIGNING_KEY":       "mailgun-key",
		"SERVICE_DESK_POSTMARK_WEBHOOK_USERNAME": "pm",
		"SERVICE_DESK_POSTMARK_WEBHOOK_PASSWORD": "secret",
		"SERVICE_DESK_SENDGRID_WEBHOOK_USERNAME": "sg",
		"SERVICE_DESK_SENDGRID_WEBHOOK_PASSWORD": "secret",
		"SERVICE_DESK_RESEND_WEBHOOK_SECRET":     "whsec_" + base64.StdEncoding.EncodeToString([]byte(resendKey)),
		"SERVICE_DESK_RESEND_API_KEY":            "re_key",
	}), laraveltest.RefreshDatabase)
}

// store saves an inbound email and runs its job.
func store(t *testing.T, client *laraveltest.Client, queued *queuetest.Fake, m sd.InboundMessage) sd.InboundEmail {
	t.Helper()
	ctx := client.Context()
	e, created, err := sd.StoreInbound(ctx, "", m)
	must(t, err)
	if !created {
		t.Fatal("email was not created")
	}
	queued.AssertPushed(func(j queuetest.Job[sd.ProcessInboundEmail]) bool { return j.Job.Email.ID == e.ID })
	client.Attempt(sd.ProcessInboundEmail{Email: e}).AssertSucceeded()
	must(t, model.Refresh(ctx, &e))
	return e
}

func TestAnInboundEmailOpensATicketThenReplies(t *testing.T) {
	client := newMailApp(t)
	ctx := client.Context()
	events := eventtest.New(client, eventtest.Only(sd.InboundEmailReceived{}, sd.InboundEmailProcessed{}))
	queued := queuetest.New(client, queuetest.Only(sd.ProcessInboundEmail{}))
	_, err := sd.MakeDepartment(ctx, "Support", "")
	must(t, err)

	e := store(t, client, queued, sd.InboundMessage{MessageID: "<first@example.com>", From: "Sender <sender@example.com>",
		To: []string{"help@acme.com"}, Subject: "I need help", TextBody: "<img src=x onerror=alert(1)>\n\nOn Monday Bob wrote:\n> old"})
	if e.Status != sd.InboundProcessed || e.TicketID == nil || deref(e.FromName) != "Sender" {
		t.Fatalf("email = %+v", e)
	}
	ticket, err := model.Find[sd.Ticket](ctx, *e.TicketID)
	must(t, err)
	if ticket.Title != "I need help" || ticket.Source != "email" || ticket.Description != "&lt;img src=x onerror=alert(1)&gt;" || ticket.UserID != "1" {
		t.Errorf("ticket = %+v", ticket)
	}

	reply := store(t, client, queued, sd.InboundMessage{MessageID: "<second@example.com>", From: "sender@example.com",
		InReplyTo: "<first@example.com>", Subject: "Re: I need help", HTMLBody: "<p>Hi &lt;b&gt;</p><script>x</script>"})
	if reply.Status != sd.InboundProcessed || reply.CommentID == nil || *reply.TicketID != ticket.ID {
		t.Fatalf("reply = %+v", reply)
	}
	comments, err := ticket.Comments(ctx, false)
	must(t, err)
	if len(comments) != 1 || comments[0].Body != "Hi &lt;b&gt;x" {
		t.Errorf("comments = %+v", comments)
	}

	// A reply to the reply threads through the comment's Message-ID; then by the subject.
	third := store(t, client, queued, sd.InboundMessage{From: "sender@example.com", References: "<x@y> <second@example.com>", TextBody: "again"})
	fourth := store(t, client, queued, sd.InboundMessage{From: "sender@example.com", Subject: "About " + ticket.ReferenceNumber, TextBody: "more"})
	if *third.TicketID != ticket.ID || *fourth.TicketID != ticket.ID {
		t.Errorf("threading: %v, %v", *third.TicketID, *fourth.TicketID)
	}
	empty := store(t, client, queued, sd.InboundMessage{From: "sender@example.com", InReplyTo: "<first@example.com>", TextBody: "> only a quote"})
	if empty.Status != sd.InboundIgnored {
		t.Errorf("empty reply status = %s", empty.Status)
	}
	events.AssertDispatchedTimes[sd.InboundEmailReceived](5)
	events.AssertDispatchedTimes[sd.InboundEmailProcessed](4)
}

func TestInboundEmailFailures(t *testing.T) {
	client := newMailApp(t)
	ctx := client.Context()
	queued := queuetest.New(client, queuetest.Only(sd.ProcessInboundEmail{}))

	stranger := store(t, client, queued, sd.InboundMessage{From: "who@example.com", Subject: "Hi", TextBody: "x"})
	if stranger.Status != sd.InboundIgnored || stranger.TicketID != nil {
		t.Errorf("stranger = %+v", stranger)
	}
	noDepartment := store(t, client, queued, sd.InboundMessage{From: "sender@example.com", Subject: "Hi", TextBody: "x"})
	if noDepartment.Status != sd.InboundFailed || deref(noDepartment.ErrorMessage) != "No active department found to assign the ticket." {
		t.Errorf("no department = %+v", noDepartment)
	}
	// Not pending: left alone.
	client.Attempt(sd.ProcessInboundEmail{Email: noDepartment}).AssertSucceeded()

	_, created, err := sd.StoreInbound(ctx, "", sd.InboundMessage{MessageID: stranger.MessageID, From: "sender@example.com"})
	must(t, err)
	if created {
		t.Error("a redelivery was stored twice")
	}
}

func TestTheChannelPicksTheDepartment(t *testing.T) {
	client := newMailApp(t)
	ctx := client.Context()
	queued := queuetest.New(client, queuetest.Only(sd.ProcessInboundEmail{}))
	_, err := sd.MakeDepartment(ctx, "Support", "")
	must(t, err)
	billing, err := sd.MakeDepartment(ctx, "Billing", "")
	must(t, err)
	channel := sd.EmailChannel{Name: "Billing", Driver: "postmark", EmailAddress: "billing@acme.com", DepartmentID: &billing.ID,
		Settings: crypt.NewEncrypted(map[string]any{"token": "x"}), IsActive: true}
	must(t, model.Create(ctx, &channel))

	e := store(t, client, queued, sd.InboundMessage{From: "sender@example.com", To: []string{"billing@acme.com"}, Subject: "Invoice", TextBody: "x"})
	if e.EmailChannelID == nil || *e.EmailChannelID != channel.ID {
		t.Fatalf("channel = %v", e.EmailChannelID)
	}
	ticket, err := model.Find[sd.Ticket](ctx, *e.TicketID)
	must(t, err)
	if ticket.DepartmentID != billing.ID {
		t.Errorf("department = %d", ticket.DepartmentID)
	}
	must(t, model.Refresh(ctx, &channel))
	if channel.Settings.Value["token"] != "x" {
		t.Errorf("settings = %v", channel.Settings.Value)
	}
}

func post(client *laraveltest.Client, driver, contentType string, body []byte, edit func(r *http.Request)) *webtest.Response {
	req := httptest.NewRequest("POST", "/service-desk/webhooks/"+driver, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	if edit != nil {
		edit(req)
	}
	return client.Do(req)
}

func stored(t *testing.T, client *laraveltest.Client) []sd.InboundEmail {
	t.Helper()
	emails, err := model.Query[sd.InboundEmail]().OrderBy("id").Get(client.Context())
	must(t, err)
	return emails
}

func TestPostmarkAndSendGridWebhooksNeedBasicAuth(t *testing.T) {
	client := newMailApp(t)
	queuetest.New(client)
	body, _ := json.Marshal(map[string]any{"MessageID": "pm-1", "FromFull": map[string]string{"Email": "sender@example.com", "Name": "Sender"},
		"ToFull": []map[string]string{{"Email": "help@acme.com"}}, "Subject": "Hi", "TextBody": "Body",
		"Headers": []map[string]string{{"Name": "In-Reply-To", "Value": "<a@b>"}}})
	post(client, "postmark", "application/json", body, nil).AssertForbidden()
	post(client, "postmark", "application/json", body, func(r *http.Request) { r.SetBasicAuth("pm", "wrong") }).AssertForbidden()
	post(client, "postmark", "application/json", body, func(r *http.Request) { r.SetBasicAuth("pm", "secret") }).AssertOK()

	form := url.Values{"headers": {"Message-ID: <sg-1@example.com>\nReferences: <r@x>"}, "from": {"Sender <sender@example.com>"},
		"to": {"help@acme.com"}, "envelope": {`{"to":["help@acme.com"],"from":"sender@example.com"}`}, "subject": {"Sg"}, "text": {"Body"}}
	post(client, "sendgrid", "application/x-www-form-urlencoded", []byte(form.Encode()), func(r *http.Request) { r.SetBasicAuth("pm", "secret") }).AssertForbidden()
	post(client, "sendgrid", "application/x-www-form-urlencoded", []byte(form.Encode()), func(r *http.Request) { r.SetBasicAuth("sg", "secret") }).AssertOK()

	emails := stored(t, client)
	if len(emails) != 2 {
		t.Fatalf("emails = %+v", emails)
	}
	if emails[0].MessageID != "pm-1" || emails[0].FromAddress != "sender@example.com" || deref(emails[0].InReplyTo) != "<a@b>" || emails[0].ToAddresses.V[0] != "help@acme.com" {
		t.Errorf("postmark = %+v", emails[0])
	}
	if emails[1].MessageID != "<sg-1@example.com>" || deref(emails[1].References) != "<r@x>" || emails[1].FromAddress != "sender@example.com" {
		t.Errorf("sendgrid = %+v", emails[1])
	}
}

func TestMailgunWebhookChecksItsSignature(t *testing.T) {
	client := newMailApp(t)
	queuetest.New(client)
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte("mailgun-key"))
	mac.Write([]byte(timestamp + "tok"))
	form := url.Values{"timestamp": {timestamp}, "token": {"tok"}, "signature": {hex.EncodeToString(mac.Sum(nil))},
		"Message-Id": {"<mg-1@example.com>"}, "from": {"Sender <sender@example.com>"}, "recipient": {"help@acme.com"},
		"subject": {"Mg"}, "body-plain": {"Body"}}
	post(client, "mailgun", "application/x-www-form-urlencoded", []byte(form.Encode()), nil).AssertOK()
	form.Set("token", "other")
	post(client, "mailgun", "application/x-www-form-urlencoded", []byte(form.Encode()), nil).AssertForbidden()

	if emails := stored(t, client); len(emails) != 1 || emails[0].MessageID != "<mg-1@example.com>" || deref(emails[0].TextBody) != "Body" {
		t.Errorf("emails = %+v", emails)
	}
}

func TestResendWebhookFetchesTheBody(t *testing.T) {
	client := newMailApp(t)
	queuetest.New(client)
	fake := httpclienttest.New(client).Respond("api.resend.com/*", httpclienttest.JSON(map[string]any{
		"text": "Fetched body", "headers": []map[string]string{{"name": "In-Reply-To", "value": "<orig@x>"}}}))
	sign := func(body []byte) func(r *http.Request) {
		return func(r *http.Request) {
			id, ts := "msg_1", strconv.FormatInt(time.Now().Unix(), 10)
			mac := hmac.New(sha256.New, []byte(resendKey))
			mac.Write([]byte(id + "." + ts + "."))
			mac.Write(body)
			r.Header.Set("Svix-Id", id)
			r.Header.Set("Svix-Timestamp", ts)
			r.Header.Set("Svix-Signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		}
	}
	other, _ := json.Marshal(map[string]any{"type": "email.sent", "data": map[string]any{}})
	res := post(client, "resend", "application/json", other, sign(other)).AssertOK()
	if !strings.Contains(res.Body, "ignored") {
		t.Errorf("body = %s", res.Body)
	}
	body, _ := json.Marshal(map[string]any{"type": "email.received", "data": map[string]any{"email_id": "em_1",
		"message_id": "<rs-1@example.com>", "from": "sender@example.com", "to": []string{"help@acme.com"}, "subject": "Rs"}})
	post(client, "resend", "application/json", body, nil).AssertForbidden()
	post(client, "resend", "application/json", body, sign(body)).AssertOK()

	fake.AssertSent(func(r *httpclienttest.Request) bool {
		return strings.HasSuffix(r.URL, "/emails/em_1") && r.HasHeader("Authorization", "Bearer re_key")
	})
	if emails := stored(t, client); len(emails) != 1 || deref(emails[0].TextBody) != "Fetched body" || deref(emails[0].InReplyTo) != "<orig@x>" {
		t.Errorf("emails = %+v", emails)
	}
}

func TestCleanInboundEmails(t *testing.T) {
	client := newMailApp(t)
	ctx := client.Context()
	queuetest.New(client)
	for i, status := range []string{sd.InboundProcessed, sd.InboundIgnored, sd.InboundFailed, sd.InboundProcessed} {
		e, _, err := sd.StoreInbound(ctx, "", sd.InboundMessage{From: "sender@example.com"})
		must(t, err)
		created := time.Now().AddDate(0, 0, -40)
		if i == 3 {
			created = time.Now()
		}
		must(t, model.Update(ctx, &e, db.Values{"status": status, "created_at": created}))
	}
	deleted, err := sd.CleanInboundEmails(ctx, 0)
	must(t, err)
	if deleted != 2 || len(stored(t, client)) != 2 {
		t.Errorf("deleted = %d", deleted)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
