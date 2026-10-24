"""The label rule (design F4, 5.2 "Labels and their delay"; plan 5L, L3): one final label per article.

The section of a published article may be corrected during the first 24 h after publication; at
final_at = published_at + 24 h it is locked (article-service answers 409). The label of an article
is therefore the section of its last version (in commit_lsn order) with valid_from < final_at, and
the text of the example is the text of that same version, so text and label always belong
together. When no version precedes final_at (an article published before the slot, known only
from its snapshot row), the earliest version is taken: after final_at the section cannot change.
Earlier sections of the same article are not labels, whatever happened to the text; edits
after final_at change nothing. An article whose last version before final_at is a delete has no
label. A label exists only once final_at has passed: consumers filter final_at against their own
moment (training: final_at <= as_of; author_stats: final_at < event_timestamp).

One rule for everything that needs labels: training turns it into entity_df, build_features counts
it per author (author_stats). STAFF_ID is the user of every article without a Guardian contributor.
"""

STAFF_ID = "staff"

LABELS_SQL = """
SELECT article_id, version_id, commit_lsn, valid_from, author_id, section_id AS label,
       published_at, published_at + INTERVAL 24 HOUR AS final_at,
       coalesce(suggested_at, published_at) AS event_timestamp,
       sha256(concat_ws(chr(10), coalesce(headline, ''), coalesce(standfirst, ''), coalesce(body, ''))) AS text_hash,
       headline, standfirst, body,
       NOT coalesce(suggestion_shown, false) AS in_holdout,
       ingested_hour
FROM (
    SELECT * FROM clean.articles
    WHERE published_at IS NOT NULL
    QUALIFY row_number() OVER (
        PARTITION BY article_id
        ORDER BY valid_from < published_at + INTERVAL 24 HOUR DESC,
                 CASE WHEN valid_from < published_at + INTERVAL 24 HOUR THEN commit_lsn ELSE -commit_lsn END DESC,
                 version_id DESC) = 1
)
WHERE op <> 'D' AND status = 'published' AND section_id IS NOT NULL
"""


def labels_cte(name: str = "labels") -> str:
    """Returns the rule as a WITH clause named name, for queries that build on the labels."""
    return f"WITH {name} AS ({LABELS_SQL})"
