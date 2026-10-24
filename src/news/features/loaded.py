"""How far the lakehouse is loaded: the latest as_of a training run may use (design 5.4 "The training
time as_of"; plans 6.3, 8.5).

"Loaded" is read from the lake itself: the end of the newest raw hour with a manifest (extract
writes one every hour, also an hour without changes), unless the newest hour with article changes
is not in clean.articles yet (its load has not run or failed): then loading ends where that hour
starts. The module needs only raw and clean, not Feast, so the sensor wait_for_load of the DAG
train_classifier runs it in the Airflow image.
"""

from datetime import datetime, timedelta

from news.cdc.raw import RawChangeWriter
from news.clean import CleanArticlesTable
from news.features.entity_df import utc_time


def loaded_until(raw: RawChangeWriter, clean: CleanArticlesTable) -> datetime | None:
    """Returns the end of the last raw hour whose changes are in clean.articles, or None before the
    first hour."""
    hours = raw.hours()
    if not hours:
        return None
    for label in reversed(hours):
        start = utc_time(label)
        if (raw.manifest(start) or {}).get("tables", {}).get("articles", {}).get("rows"):
            if not clean.ingested(label):
                return start
            break
    return utc_time(hours[-1]) + timedelta(hours=1)
