package servicedesk

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/str"
)

// MakeKBCategory creates an active knowledge base category; the slug comes from the name.
// visibility "" = public.
func MakeKBCategory(ctx context.Context, name string, parentID *int64, visibility Visibility) (KBCategory, error) {
	c := KBCategory{ParentID: parentID, Name: name, Slug: str.Slug(name), Visibility: string(cmp.Or(visibility, VisibilityPublic)), IsActive: true}
	return c, model.Create(ctx, &c)
}

// Articles are the category's published articles, most viewed first.
func (c *KBCategory) Articles() *model.Builder[KBArticle] {
	return PublishedArticles().WhereEq("category_id", c.ID).OrderByDesc("view_count")
}

// NewArticle is what a new article needs.
type NewArticle struct {
	CategoryID int64
	Title      string
	Content    string
	Excerpt    string
	// Visibility "" = public; VisibilityInternal is for operators only.
	Visibility     Visibility
	SEOTitle       string
	SEODescription string
}

// ArticleChanges are the edits for KBArticle.Revise; "" keeps the current value.
type ArticleChanges struct {
	Title, Content, Excerpt string
}

func uniqueSlug(ctx context.Context, title string) (string, error) {
	base := str.Slug(title)
	slug := base
	for n := 2; ; n++ {
		taken, err := model.Query[KBArticle]().WhereEq("slug", slug).Exists(ctx)
		if err != nil || !taken {
			return slug, err
		}
		slug = fmt.Sprintf("%s-%d", base, n)
	}
}

// WriteArticle writes a draft (version 1). The slug comes from the title, suffixed -2, -3... when
// taken.
func WriteArticle(ctx context.Context, n NewArticle, author Actor) (KBArticle, error) {
	slug, err := uniqueSlug(ctx, n.Title)
	if err != nil {
		return KBArticle{}, err
	}
	a := KBArticle{UUID: str.UUID(), CategoryID: n.CategoryID, Title: n.Title, Slug: slug, Content: n.Content,
		Excerpt: opt(n.Excerpt), AuthorType: author.Kind, AuthorID: author.ID, Status: string(ArticleStatusDraft),
		Visibility: string(cmp.Or(n.Visibility, VisibilityPublic)), SEOTitle: opt(n.SEOTitle), SEODescription: opt(n.SEODescription),
		CurrentVersion: 1, Metadata: ptr(db.NewJSON(map[string]any{"author": author.Snapshot()}))}
	if err := model.Create(ctx, &a); err != nil {
		return a, err
	}
	if err := a.snapshot(ctx, 1, author, "Initial version"); err != nil {
		return a, err
	}
	return a, emit(ctx, ArticleCreated{Article: a})
}

func (a *KBArticle) snapshot(ctx context.Context, version int, editor Actor, notes string) error {
	return model.Create(ctx, &KBArticleVersion{ArticleID: a.ID, VersionNumber: version, Title: a.Title, Content: a.Content,
		Excerpt: a.Excerpt, EditorType: editor.Kind, EditorID: editor.ID, ChangeNotes: opt(notes), VersionedAt: time.Now()})
}

// Revise edits the article. With versioning on (SERVICE_DESK_KB_VERSIONING, default true) the new
// text is saved as the next version. notes "" = none.
func (a *KBArticle) Revise(ctx context.Context, changes ArticleChanges, editor Actor, notes string) error {
	values := db.Values{"title": cmp.Or(changes.Title, a.Title), "content": cmp.Or(changes.Content, a.Content)}
	if changes.Excerpt != "" {
		values["excerpt"] = changes.Excerpt
	}
	if err := model.Update(ctx, a, values); err != nil {
		return err
	}
	if !settings(ctx).KBVersioning {
		return nil
	}
	version := a.CurrentVersion + 1
	if err := a.snapshot(ctx, version, editor, notes); err != nil {
		return err
	}
	return model.Update(ctx, a, db.Values{"current_version": version})
}

// Versions lists the versions, oldest first.
func (a *KBArticle) Versions(ctx context.Context) ([]KBArticleVersion, error) {
	return model.Query[KBArticleVersion]().WhereEq("article_id", a.ID).OrderBy("version_number").Get(ctx)
}

// CurrentStatus is the article's status.
func (a *KBArticle) CurrentStatus() ArticleStatus { return ArticleStatus(a.Status) }

// Publish publishes the article, dispatching ArticlePublished.
func (a *KBArticle) Publish(ctx context.Context) error {
	if err := model.Update(ctx, a, db.Values{"status": string(ArticleStatusPublished), "published_at": time.Now()}); err != nil {
		return err
	}
	return emit(ctx, ArticlePublished{Article: *a})
}

// Archive archives the article.
func (a *KBArticle) Archive(ctx context.Context) error {
	return model.Update(ctx, a, db.Values{"status": string(ArticleStatusArchived)})
}

// RecordView counts a view.
func (a *KBArticle) RecordView(ctx context.Context) error {
	// ponytail: read-modify-write, two concurrent views can count once; fine for a popularity sort.
	return model.Update(ctx, a, db.Values{"view_count": a.ViewCount + 1})
}

// Feedback records "was this helpful?" and bumps the matching counter. user may be nil; comment
// and ipAddress "" = none.
func (a *KBArticle) Feedback(ctx context.Context, helpful bool, user *Actor, comment, ipAddress string) (KBArticleFeedback, error) {
	f := KBArticleFeedback{ArticleID: a.ID, IsHelpful: helpful, Comment: opt(comment), IPAddress: opt(ipAddress), GivenAt: time.Now()}
	if user != nil {
		f.UserType, f.UserID = &user.Kind, &user.ID
	}
	if err := model.Create(ctx, &f); err != nil {
		return f, err
	}
	values := db.Values{"not_helpful_count": a.NotHelpfulCount + 1}
	if helpful {
		values = db.Values{"helpful_count": a.HelpfulCount + 1}
	}
	if err := model.Update(ctx, a, values); err != nil {
		return f, err
	}
	return f, emit(ctx, ArticleFeedbackReceived{Article: *a, Feedback: f})
}

// PublishedArticles are the published articles.
func PublishedArticles() *model.Builder[KBArticle] {
	return model.Query[KBArticle]().WhereEq("status", string(ArticleStatusPublished))
}

// SearchArticles finds published articles whose title or content contains text (ignoring case),
// most viewed first. internal also searches internal articles.
func SearchArticles(ctx context.Context, text string, internal bool, limit int) ([]KBArticle, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	q := likeAny(PublishedArticles(), text, "title", "content")
	if !internal {
		q = q.WhereEq("visibility", string(VisibilityPublic))
	}
	return q.OrderByDesc("view_count").Limit(limit).Get(ctx)
}

// FindArticleBySlug finds an article (a *db.NotFoundError when none).
func FindArticleBySlug(ctx context.Context, slug string) (KBArticle, error) {
	return model.Query[KBArticle]().WhereEq("slug", slug).First(ctx)
}

// LinkTicket links the article to ticket (no-op when linked), logged on the ticket.
func (a *KBArticle) LinkTicket(ctx context.Context, ticket *Ticket) error {
	linked, err := model.Query[KBArticleTicket]().WhereEq("article_id", a.ID).WhereEq("ticket_id", ticket.ID).Exists(ctx)
	if err != nil || linked {
		return err
	}
	if err := model.Create(ctx, &KBArticleTicket{ArticleID: a.ID, TicketID: ticket.ID, LinkedAt: time.Now()}); err != nil {
		return err
	}
	return logSystem(ctx, ticket.ID, ActionArticleLinked, fmt.Sprintf("Article %s linked.", a.Slug))
}

// SyncTags replaces the article's tags.
func (a *KBArticle) SyncTags(ctx context.Context, tagIDs []int64) error {
	_, _, err := syncTaggables(ctx, taggableArticle, a.ID, tagIDs)
	return err
}

// Tags lists the article's tags by name.
func (a *KBArticle) Tags(ctx context.Context) ([]Tag, error) {
	return tagsOf(ctx, taggableArticle, a.ID)
}

// SuggestedArticles are the public articles matching the ticket's title, to show before an
// operator answers. Empty when the knowledge base is off.
func (t *Ticket) SuggestedArticles(ctx context.Context, limit int) ([]KBArticle, error) {
	if !settings(ctx).KBEnabled {
		return nil, nil
	}
	return SearchArticles(ctx, t.Title, false, limit)
}

// UpdateSuggestedArticles stores the top five suggestions' ids under
// metadata.suggested_articles.
func (t *Ticket) UpdateSuggestedArticles(ctx context.Context) ([]int64, error) {
	articles, err := t.SuggestedArticles(ctx, 5)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(articles))
	for i, a := range articles {
		ids[i] = a.ID
	}
	metadata := map[string]any{}
	if t.Metadata != nil {
		for k, v := range t.Metadata.V {
			metadata[k] = v
		}
	}
	metadata["suggested_articles"] = ids
	return ids, model.Update(ctx, t, db.Values{"metadata": db.NewJSON(metadata)})
}

// LinkedArticles are the articles linked to the ticket.
func (t *Ticket) LinkedArticles(ctx context.Context) ([]KBArticle, error) {
	links, err := model.Query[KBArticleTicket]().WhereEq("ticket_id", t.ID).Get(ctx)
	if err != nil || len(links) == 0 {
		return nil, err
	}
	ids := make([]int64, len(links))
	for i, l := range links {
		ids[i] = l.ArticleID
	}
	return model.Query[KBArticle]().WhereIn("id", ids).Get(ctx)
}
