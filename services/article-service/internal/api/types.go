package api

import "time"

// Article is an article as the API returns it. The holdout flag and the model version are never
// exposed: a publisher must not learn which articles are in the holdout (design 5.4, F5).
type Article struct {
	ID               string     `json:"id" doc:"Guardian article id, or newsroom/yyyy/mon/dd/slug for a hand-made draft"`
	AuthorID         string     `json:"author_id" doc:"users.id of the writer: a Guardian contributor tag, staff or admin"`
	Status           string     `json:"status" enum:"draft,published" doc:"State machine status (F1)"`
	Headline         string     `json:"headline"`
	Standfirst       string     `json:"standfirst"`
	Body             string     `json:"body"`
	SuggestedSection *string    `json:"suggested_section,omitempty" doc:"Model suggestion for the current text; absent while none exists or in the holdout (F3, F5)"`
	SuggestedAt      *time.Time `json:"suggested_at,omitempty"`
	Section          *string    `json:"section,omitempty" doc:"Section chosen at publication; the label"`
	PublishedBy      *string    `json:"published_by,omitempty" doc:"User who published"`
	PublishedAt      *time.Time `json:"published_at,omitempty"`
	LockVersion      int        `json:"lock_version" minimum:"1" doc:"Send it back in If-Match when editing (optimistic locking)"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	Replayed         bool       `json:"replayed" doc:"Replayed from the Guardian corpus: the times are Guardian's, not the time of the request (F11)"`
}

// ArticleText is the text of a draft as it is created or replaced.
type ArticleText struct {
	Headline   string `json:"headline" minLength:"1" maxLength:"300"`
	Standfirst string `json:"standfirst,omitempty" maxLength:"2000"`
	Body       string `json:"body,omitempty" maxLength:"200000"`
}

// AuthorRef names the writer of a draft created by the admin; an unknown id becomes a writer.
type AuthorRef struct {
	ID   string `json:"id" minLength:"1" maxLength:"300" pattern:"^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9._-]+)*$" doc:"Guardian contributor tag such as profile/donna-lu, or staff"`
	Name string `json:"name,omitempty" maxLength:"200" doc:"Display name; required when the author is new"`
}

// NewArticle is the body of POST /articles.
type NewArticle struct {
	ID         string     `json:"id,omitempty" maxLength:"300" pattern:"^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9._-]+)+$" doc:"Guardian article id; omit to get newsroom/yyyy/mon/dd/slug-xxxx"`
	Author     *AuthorRef `json:"author,omitempty" doc:"Admin only: the writer of the draft; omit to be the author yourself"`
	Headline   string     `json:"headline" minLength:"1" maxLength:"300"`
	Standfirst string     `json:"standfirst,omitempty" maxLength:"2000"`
	Body       string     `json:"body,omitempty" maxLength:"200000"`
	CreatedAt  *time.Time `json:"created_at,omitempty" doc:"Admin only, for a replay: the Guardian time of the draft (firstPublicationDate − 1 h); not in the future. Omit for now"`
}

// ArticleOutput is a response that carries one article.
type ArticleOutput struct {
	Body Article
}

// CreatedArticleOutput is the response of creation: 201 for a new article, 200 when an article
// with this id already existed and is returned unchanged.
type CreatedArticleOutput struct {
	Status int
	Body   Article
}

// ArticleListOutput is a response that carries a page of articles.
type ArticleListOutput struct {
	Body struct {
		Items []Article `json:"items"`
	}
}

// SummaryOutput is what the newsroom database holds, for the admin panel next to the corpus period.
type SummaryOutput struct {
	Body struct {
		Drafts    int     `json:"drafts" doc:"Articles in status draft"`
		Published int     `json:"published" doc:"Articles in status published"`
		FirstDay  *string `json:"first_day" doc:"Earliest date in an article id (yyyy-mm-dd), null when there is none"`
		LastDay   *string `json:"last_day" doc:"Latest date in an article id (yyyy-mm-dd), null when there is none"`
		Days      int     `json:"days" doc:"Distinct dates among the article ids"`
		Undated   int     `json:"undated" doc:"Articles whose id has no section/yyyy/mon/dd/ date"`
	}
}

// ResetOutput is what POST /admin/reset deleted.
type ResetOutput struct {
	Body struct {
		Articles int `json:"articles" doc:"Articles deleted (drafts and published)"`
		Writers  int `json:"writers" doc:"Users deleted: every writer except the seeded staff"`
	}
}

// ArticleIDInput identifies one article in the path; slashes of a Guardian id are sent as %2F.
type ArticleIDInput struct {
	ID string `path:"id" maxLength:"300" doc:"Article id, URL-encoded (science%2F2026%2Fnov%2F20%2Fslug)"`
}

// LoginInput is the user id and password to log in with (design 6.4).
type LoginInput struct {
	Body struct {
		UserID   string `json:"user_id" minLength:"1" maxLength:"300" doc:"admin, or a writer id such as profile/donna-lu"`
		Password string `json:"password" minLength:"1" maxLength:"72" doc:"ADMIN_PASSWORD, or WRITER_PASSWORD shared by writers"`
	}
}

// TokenOutput is the JWT issued at login and the identity it carries.
type TokenOutput struct {
	Body struct {
		AccessToken string    `json:"access_token" doc:"Send as Authorization: Bearer <token>"`
		TokenType   string    `json:"token_type" enum:"bearer"`
		ExpiresAt   time.Time `json:"expires_at"`
		UserID      string    `json:"user_id"`
		Role        string    `json:"role" enum:"writer,admin"`
	}
}

// CreateArticleInput is a new draft.
type CreateArticleInput struct {
	Body NewArticle
}

// UpdateArticleInput replaces the text of a draft if the client saw its latest version.
type UpdateArticleInput struct {
	ID      string `path:"id" maxLength:"300" doc:"Article id, URL-encoded"`
	IfMatch int    `header:"If-Match" required:"true" minimum:"1" maximum:"2147483647" doc:"lock_version the client last read; 409 if it changed"`
	Body    ArticleText
}

// PublishInput is the publisher's decision: the section the article is published under.
type PublishInput struct {
	ID   string `path:"id" maxLength:"300" doc:"Article id, URL-encoded"`
	Body struct {
		FinalSection string     `json:"final_section" enum:"sport,arts,screen,lifestyle,business,politics,society,environment,science-tech" doc:"Equal to the suggestion means accepted, otherwise changed"`
		PublishedAt  *time.Time `json:"published_at,omitempty" doc:"Admin only, for a replay: the Guardian firstPublicationDate; not in the future nor before the draft's last change. Omit for now"`
	}
}

// EditPublishedInput is a change to a published article: any of the text fields and the section;
// omitted fields stay as they are.
type EditPublishedInput struct {
	ID      string `path:"id" maxLength:"300" doc:"Article id, URL-encoded"`
	IfMatch int    `header:"If-Match" required:"true" minimum:"1" maximum:"2147483647" doc:"lock_version the client last read; 409 if it changed"`
	Body    struct {
		Headline   *string `json:"headline,omitempty" minLength:"1" maxLength:"300"`
		Standfirst *string `json:"standfirst,omitempty" maxLength:"2000"`
		Body       *string `json:"body,omitempty" maxLength:"200000"`
		Section    *string `json:"section,omitempty" enum:"sport,arts,screen,lifestyle,business,politics,society,environment,science-tech" doc:"A new section is a correction of the label, allowed during the first 24 h after publication; later 409 (the label is final, F4)"`
	}
}

// ListArticlesInput pages through articles of one status, most recently changed first.
type ListArticlesInput struct {
	Status string `query:"status" enum:"draft,published" default:"draft" doc:"Writers see only their own drafts"`
	Limit  int    `query:"limit" default:"50" minimum:"1" maximum:"200"`
}
