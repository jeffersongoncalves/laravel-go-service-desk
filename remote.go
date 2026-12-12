package servicedesk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/httpclient"
)

// Remote is the satellite side of the ticket API: an app without the service desk database
// reaches a central one over signed HTTP. Only requester actions exist; assigning, notes and
// deleting stay in the central operator console.
type Remote struct {
	BaseURL, AppKey, Secret string
	Timeout                 time.Duration
}

// RemoteFrom is the Remote of Config.APIURL, APIAppKey, APISecret and APITimeout.
func RemoteFrom(ctx context.Context) *Remote {
	cfg := settings(ctx)
	return &Remote{BaseURL: cfg.APIURL, AppKey: cfg.APIAppKey, Secret: cfg.APISecret, Timeout: cfg.APITimeout}
}

// APIError is a non-2xx answer of the central app. Status 401 = our signature was rejected, 404 =
// no such ticket for this app, 422 = invalid input or a refused action (Body says why).
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("servicedesk: the service desk API answered %d: %s", e.Status, e.Body)
}

// RemoteTicket is a ticket as the API shows it.
type RemoteTicket struct {
	UUID            string  `json:"uuid"`
	ReferenceNumber string  `json:"reference_number"`
	DepartmentID    int64   `json:"department_id"`
	CategoryID      *int64  `json:"category_id"`
	Title           string  `json:"title"`
	Description     string  `json:"description"`
	Status          string  `json:"status"`
	Priority        string  `json:"priority"`
	Source          string  `json:"source"`
	RequesterName   *string `json:"requester_name"`
	RequesterEmail  *string `json:"requester_email"`
	DueAt           *string `json:"due_at"`
	ClosedAt        *string `json:"closed_at"`
	CreatedAt       *string `json:"created_at"`
	UpdatedAt       *string `json:"updated_at"`
}

// RemoteComment is a reply added over the API.
type RemoteComment struct {
	UUID        string  `json:"uuid"`
	Body        string  `json:"body"`
	AuthorName  *string `json:"author_name"`
	AuthorEmail *string `json:"author_email"`
	CreatedAt   *string `json:"created_at"`
}

// RemoteAttachment is an attachment; Contents is filled by Download only.
type RemoteAttachment struct {
	UUID      string  `json:"uuid"`
	FileName  string  `json:"file_name"`
	MimeType  *string `json:"mime_type"`
	FileSize  int64   `json:"file_size"`
	CreatedAt *string `json:"created_at"`
	Contents  []byte  `json:"contents,omitempty"`
}

// RemoteOption is a department or category id to send back when opening a ticket.
type RemoteOption struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

// RemotePage is the page a Tickets call returned.
type RemotePage struct {
	CurrentPage int `json:"current_page"`
	PerPage     int `json:"per_page"`
	Total       int `json:"total"`
	LastPage    int `json:"last_page"`
}

func remoteActor(a Actor) RemoteActor {
	return RemoteActor{Type: a.Kind, ID: a.ID, Name: a.Name, Email: a.Email}
}

// send signs and sends a request; path is relative to BaseURL. The signature covers the full
// request URI, so BaseURL may carry the API prefix (https://desk.example.com/service-desk/api).
func (c *Remote) send(ctx context.Context, method, path string, query url.Values, payload, out any) error {
	if c.BaseURL == "" || c.AppKey == "" || c.Secret == "" {
		return errors.New("servicedesk: the remote API needs a URL, an app key and a secret")
	}
	u, err := url.Parse(strings.TrimRight(c.BaseURL, "/") + "/" + strings.TrimLeft(path, "/"))
	if err != nil {
		return err
	}
	u.RawQuery = query.Encode()
	var body []byte
	if payload != nil {
		if body, err = json.Marshal(payload); err != nil {
			return err
		}
	}
	timestamp, nonce := strconv.FormatInt(time.Now().Unix(), 10), hex.EncodeToString(randomBytes(16))
	req := httpclient.AcceptJSON().Timeout(c.Timeout).Headers(map[string]string{HeaderApp: c.AppKey, HeaderTimestamp: timestamp,
		HeaderNonce: nonce, HeaderSignature: Signature(c.Secret, c.AppKey, method, u.RequestURI(), timestamp, nonce, body)})
	if payload != nil {
		req = req.Body(body, "application/json")
	}
	// No retry: a retried write is either a duplicate (new nonce) or a rejected replay.
	res, err := req.Send(ctx, method, u.String())
	if err != nil {
		return err
	}
	if res.Failed() {
		return &APIError{Status: res.Status, Body: res.Text()}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(res.Body, out)
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

type envelope[T any] struct {
	Data T          `json:"data"`
	Meta RemotePage `json:"meta"`
}

func call[T any](ctx context.Context, c *Remote, method, path string, query url.Values, payload any) (T, error) {
	var e envelope[T]
	err := c.send(ctx, method, path, query, payload, &e)
	return e.Data, err
}

// NewRemoteTicket is what opening a ticket over the API needs.
type NewRemoteTicket struct {
	DepartmentID int64  `json:"department_id"`
	CategoryID   *int64 `json:"category_id,omitempty"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	// Priority "" = medium.
	Priority TicketPriority `json:"priority,omitempty"`
	Source   string         `json:"source,omitempty"`
}

// OpenTicket opens a ticket for requester on the central app.
func (c *Remote) OpenTicket(ctx context.Context, requester Actor, n NewRemoteTicket) (RemoteTicket, error) {
	return call[RemoteTicket](ctx, c, http.MethodPost, "tickets", nil, struct {
		NewRemoteTicket
		Actor RemoteActor `json:"actor"`
	}{n, remoteActor(requester)})
}

// Ticket finds one of this app's tickets by uuid.
func (c *Remote) Ticket(ctx context.Context, uuid string) (RemoteTicket, error) {
	return call[RemoteTicket](ctx, c, http.MethodGet, "tickets/"+url.PathEscape(uuid), nil, nil)
}

// TicketByReference finds one of this app's tickets by reference number.
func (c *Remote) TicketByReference(ctx context.Context, reference string) (RemoteTicket, error) {
	return call[RemoteTicket](ctx, c, http.MethodGet, "tickets/by-reference", url.Values{"reference": {reference}}, nil)
}

// Tickets lists requester's tickets, newest first. status "" = any.
func (c *Remote) Tickets(ctx context.Context, requester Actor, status TicketStatus, page, perPage int) ([]RemoteTicket, RemotePage, error) {
	query := url.Values{"actor[type]": {requester.Kind}, "actor[id]": {requester.ID}}
	if status != "" {
		query.Set("status", string(status))
	}
	if page > 0 {
		query.Set("page", strconv.Itoa(page))
	}
	if perPage > 0 {
		query.Set("per_page", strconv.Itoa(perPage))
	}
	var e envelope[[]RemoteTicket]
	err := c.send(ctx, http.MethodGet, "tickets", query, nil, &e)
	return e.Data, e.Meta, err
}

// RemoteChanges are the fields a requester may edit; nil = unchanged.
type RemoteChanges struct {
	Title       *string         `json:"title,omitempty"`
	Description *string         `json:"description,omitempty"`
	Priority    *TicketPriority `json:"priority,omitempty"`
	CategoryID  *int64          `json:"category_id,omitempty"`
}

// UpdateTicket edits a ticket as by.
func (c *Remote) UpdateTicket(ctx context.Context, by Actor, uuid string, changes RemoteChanges) (RemoteTicket, error) {
	return call[RemoteTicket](ctx, c, http.MethodPatch, "tickets/"+url.PathEscape(uuid), nil, struct {
		RemoteChanges
		Actor RemoteActor `json:"actor"`
	}{changes, remoteActor(by)})
}

// ChangeStatus closes or reopens a ticket (the only self-service moves); any other status is
// refused before a request is sent.
func (c *Remote) ChangeStatus(ctx context.Context, by Actor, uuid string, to TicketStatus) (RemoteTicket, error) {
	if to != Open && to != Closed {
		return RemoteTicket{}, invalid("The remote API only closes and reopens tickets, not %s.", to)
	}
	return call[RemoteTicket](ctx, c, http.MethodPost, "tickets/"+url.PathEscape(uuid)+"/status", nil,
		map[string]any{"status": to, "actor": remoteActor(by)})
}

// Reply adds a public reply.
func (c *Remote) Reply(ctx context.Context, author Actor, uuid, body string) (RemoteComment, error) {
	return call[RemoteComment](ctx, c, http.MethodPost, "tickets/"+url.PathEscape(uuid)+"/comments", nil,
		map[string]any{"body": body, "actor": remoteActor(author)})
}

// Attach uploads a file (sent base64 inline, so at most Config.MaxInlineAttachmentKB).
func (c *Remote) Attach(ctx context.Context, uploader Actor, uuid, fileName, mimeType string, contents []byte) (RemoteAttachment, error) {
	return call[RemoteAttachment](ctx, c, http.MethodPost, "tickets/"+url.PathEscape(uuid)+"/attachments", nil,
		map[string]any{"file_name": fileName, "mime_type": mimeType, "contents": contents, "actor": remoteActor(uploader)})
}

// Attachments lists a ticket's attachments, without contents.
func (c *Remote) Attachments(ctx context.Context, uuid string) ([]RemoteAttachment, error) {
	return call[[]RemoteAttachment](ctx, c, http.MethodGet, "tickets/"+url.PathEscape(uuid)+"/attachments", nil, nil)
}

// Download returns an attachment with its contents.
func (c *Remote) Download(ctx context.Context, uuid, attachmentUUID string) (RemoteAttachment, error) {
	return call[RemoteAttachment](ctx, c, http.MethodGet, "tickets/"+url.PathEscape(uuid)+"/attachments/"+url.PathEscape(attachmentUUID), nil, nil)
}

// Departments lists the central app's active departments.
func (c *Remote) Departments(ctx context.Context) ([]RemoteOption, error) {
	return call[[]RemoteOption](ctx, c, http.MethodGet, "departments", nil, nil)
}

// Categories lists a department's active categories.
func (c *Remote) Categories(ctx context.Context, departmentID int64) ([]RemoteOption, error) {
	return call[[]RemoteOption](ctx, c, http.MethodGet, "departments/"+strconv.FormatInt(departmentID, 10)+"/categories", nil, nil)
}
