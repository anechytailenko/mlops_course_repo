"""Names of the author feature columns (design 5.3), in a module without lakehouse imports, so the
logged model (news.training.model) needs neither deltalake nor DuckDB at serving time."""

import re

COUNT_FEATURE = "author_articles_30d"


def share_column(section: str) -> str:
    """Returns the feature column of one class, e.g. science-tech -> author_class_share_30d_science_tech."""
    if not re.fullmatch(r"[a-z][a-z-]*", section):
        raise ValueError(f"unexpected class name {section!r}")
    return f"author_class_share_30d_{section.replace('-', '_')}"
