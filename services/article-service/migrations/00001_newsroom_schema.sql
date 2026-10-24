-- Newsroom schema v1 (design 5.2, simplified 2026-11-28): the current state of users, sections,
-- articles and assets. Guardian ids are the keys: users.id is a contributor tag (profile/…),
-- staff or admin; articles.id is the Guardian article id. No history, event or outbox tables and
-- no triggers: every committed change reaches the lakehouse through CDC from the WAL. This
-- migration also prepares CDC: REPLICA IDENTITY FULL on articles (the long body is in every update
-- event) and the publication newsroom_cdc, which leaves users.password_hash out of the stream.
-- The replication slot is created by the CDC pipeline, not here.

-- +goose Up
CREATE TABLE users (
    id            text NOT NULL,
    name          text NOT NULL,
    role          text NOT NULL,
    password_hash text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT pk_users PRIMARY KEY (id),
    CONSTRAINT ck_users_id_format CHECK (id ~ '^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9._-]+)*$'),
    CONSTRAINT ck_users_role CHECK (role IN ('writer', 'admin')),
    CONSTRAINT ck_users_password_hash_bcrypt CHECK (password_hash LIKE '$2%')
);

CREATE TABLE sections (
    id     text NOT NULL,
    name   text NOT NULL,
    active boolean NOT NULL DEFAULT true,
    CONSTRAINT pk_sections PRIMARY KEY (id)
);

INSERT INTO sections (id, name) VALUES
    ('sport', 'Sport'),
    ('arts', 'Arts'),
    ('screen', 'Screen'),
    ('lifestyle', 'Lifestyle'),
    ('business', 'Business'),
    ('politics', 'Politics'),
    ('society', 'Society'),
    ('environment', 'Environment'),
    ('science-tech', 'Science & tech');

CREATE TABLE articles (
    id                       text NOT NULL,
    author_id                text NOT NULL,
    status                   text NOT NULL DEFAULT 'draft',
    headline                 text NOT NULL,
    standfirst               text NOT NULL DEFAULT '',
    body                     text NOT NULL DEFAULT '',
    suggested_section        text,
    suggestion_model_version text,
    suggestion_shown         boolean,
    suggested_at             timestamptz,
    section_id               text,
    published_by             text,
    published_at             timestamptz,
    lock_version             integer NOT NULL DEFAULT 1,
    created_at               timestamptz NOT NULL DEFAULT now(),
    updated_at               timestamptz NOT NULL DEFAULT now(),
    replayed                 boolean NOT NULL DEFAULT false,
    CONSTRAINT pk_articles PRIMARY KEY (id),
    CONSTRAINT fk_articles_author_id_users FOREIGN KEY (author_id) REFERENCES users (id),
    CONSTRAINT fk_articles_published_by_users FOREIGN KEY (published_by) REFERENCES users (id),
    CONSTRAINT fk_articles_suggested_section_sections FOREIGN KEY (suggested_section) REFERENCES sections (id),
    CONSTRAINT fk_articles_section_id_sections FOREIGN KEY (section_id) REFERENCES sections (id),
    CONSTRAINT ck_articles_id_format CHECK (id ~ '^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9._-]+)+$'),
    CONSTRAINT ck_articles_status CHECK (status IN ('draft', 'published')),
    CONSTRAINT ck_articles_published_has_section
        CHECK ((status = 'published' AND section_id IS NOT NULL AND published_by IS NOT NULL AND published_at IS NOT NULL)
               OR (status <> 'published' AND section_id IS NULL AND published_by IS NULL AND published_at IS NULL)),
    CONSTRAINT ck_articles_suggestion_complete
        CHECK ((suggested_section IS NULL) = (suggestion_model_version IS NULL)
               AND (suggested_section IS NULL) = (suggestion_shown IS NULL)
               AND (suggested_section IS NULL) = (suggested_at IS NULL)),
    CONSTRAINT ck_articles_lock_version_positive CHECK (lock_version >= 1),
    CONSTRAINT ck_articles_published_at_after_created_at CHECK (published_at IS NULL OR published_at >= created_at)
);

CREATE INDEX ix_articles_unsuggested_drafts ON articles (created_at)
    WHERE status = 'draft' AND suggested_section IS NULL;
CREATE INDEX ix_articles_status_updated_at ON articles (status, updated_at);
CREATE INDEX ix_articles_author_id ON articles (author_id);

CREATE TABLE article_assets (
    id           bigint GENERATED ALWAYS AS IDENTITY,
    article_id   text NOT NULL,
    s3_key       text NOT NULL,
    content_type text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT pk_article_assets PRIMARY KEY (id),
    CONSTRAINT fk_article_assets_article_id_articles
        FOREIGN KEY (article_id) REFERENCES articles (id) ON DELETE CASCADE,
    CONSTRAINT uq_article_assets_s3_key UNIQUE (s3_key)
);

ALTER TABLE articles REPLICA IDENTITY FULL;
CREATE PUBLICATION newsroom_cdc
    FOR TABLE articles, users (id, name, role, created_at), sections;

-- +goose Down
DROP PUBLICATION IF EXISTS newsroom_cdc;
DROP TABLE article_assets;
DROP TABLE articles;
DROP TABLE sections;
DROP TABLE users;
