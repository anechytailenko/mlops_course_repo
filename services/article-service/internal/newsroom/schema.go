// Package newsroom holds the Go view of the newsroom OLTP schema (design 5.2): row types,
// roles, article statuses, the 9 sections, the state machine and the access policy. The SQL
// source of truth is migrations/00001_newsroom_schema.sql; integration tests check that both agree.
package newsroom

import (
	"regexp"
	"time"
)

// Role is carried in the JWT; article-service checks it on every request (design 6.4).
type Role string

// The two roles of users.role (simplified 2026-11-28).
const (
	RoleWriter Role = "writer"
	RoleAdmin  Role = "admin"
)

// Roles lists every value allowed by ck_users_role.
var Roles = []Role{RoleWriter, RoleAdmin}

// Status is a state of the article state machine; visibility follows from it (design F1).
type Status string

// The two states: draft → published (design §2).
const (
	StatusDraft     Status = "draft"
	StatusPublished Status = "published"
)

// Statuses lists the states the service uses; each must be allowed by ck_articles_status.
var Statuses = []Status{StatusDraft, StatusPublished}

// The users the seed job creates (design 6.4): the demo admin and the writer of articles that
// have no Guardian contributor.
const (
	AdminID = "admin"
	StaffID = "staff"
)

// IDPattern is the shape of user and article ids: Guardian ids such as profile/donna-lu or
// science/2026/nov/20/slug, and the fixed ids admin and staff (ck_users_id_format). Article ids
// have at least one slash (ck_articles_id_format).
const IDPattern = `^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9._-]+)*$`

// articleID is IDPattern with at least one slash: the rule of ck_articles_id_format.
var articleID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9._-]+)+$`)

// ValidArticleID reports whether id may be an article id.
func ValidArticleID(id string) bool {
	return articleID.MatchString(id)
}

// SectionRef is one of the 9 topical classes a publisher can choose (design 5.1).
type SectionRef struct {
	ID   string
	Name string
}

// Sections are the rows the first migration inserts into sections.
var Sections = []SectionRef{
	{"sport", "Sport"},
	{"arts", "Arts"},
	{"screen", "Screen"},
	{"lifestyle", "Lifestyle"},
	{"business", "Business"},
	{"politics", "Politics"},
	{"society", "Society"},
	{"environment", "Environment"},
	{"science-tech", "Science & tech"},
}

// KnownSection reports whether id is one of Sections.
func KnownSection(id string) bool {
	for _, s := range Sections {
		if s.ID == id {
			return true
		}
	}
	return false
}

// CDCPublication and CDCTables describe the logical replication set read by the lakehouse.
const CDCPublication = "newsroom_cdc"

// CDCTables are the tables in CDCPublication.
var CDCTables = []string{"articles", "users", "sections"}

// CDCUserColumns are the users columns in CDCPublication: the password hash never leaves OLTP.
var CDCUserColumns = []string{"id", "name", "role", "created_at"}

// User is a row of users: the admin or a writer. PasswordHash is a bcrypt hash and is never
// returned by the API.
type User struct {
	ID           string
	Name         string
	Role         Role
	PasswordHash string
	CreatedAt    time.Time
}

// Article is a row of articles: the current state of one article, the suggestion for its current
// text and the section chosen at publication. A draft edit clears the suggestion, so the row at
// publication holds the text the model classified (design 5.2).
type Article struct {
	ID                     string
	AuthorID               string
	Status                 Status
	Headline               string
	Standfirst             string
	Body                   string
	SuggestedSection       *string
	SuggestionModelVersion *string
	SuggestionShown        *bool
	SuggestedAt            *time.Time
	SectionID              *string
	PublishedBy            *string
	PublishedAt            *time.Time
	LockVersion            int32
	CreatedAt              time.Time
	UpdatedAt              time.Time
	Replayed               bool
}

// ArticleAsset is a row of article_assets: the MinIO key of one image of an article.
type ArticleAsset struct {
	ID          int64
	ArticleID   string
	S3Key       string
	ContentType string
	CreatedAt   time.Time
}
