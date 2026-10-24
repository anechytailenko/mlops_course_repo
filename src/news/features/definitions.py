"""The Feast definitions of Newsroom (design 5.3; plan 6.1): entity author, the feature view over
features.author_stats and the feature service section_classifier_v1.

features.author_stats is the offline store itself: Feast reads the Delta table where build_features
wrote it, nothing is copied. The source names no s3_endpoint_override: with one, the DuckDB offline
store passes storage options that DuckDB's delta_scan rejects; MinIO is reached through the DuckDB
secret of news.feature_store instead. Entity type and schema are explicit, so feast apply does not
open the table to infer them. TTL is 48 h (design 5.3): rows are written for 00:00 of each day, so
one failed nightly build_features is tolerated and a second makes the features missing.
"""

from collections.abc import Sequence
from datetime import timedelta

from feast import Entity, FeatureService, FeatureView, Field, FileSource, ValueType
from feast.data_format import DeltaFormat
from feast.types import Float64, Int64, String

from news.features.author_stats import AUTHOR_STATS_URI, share_column

FEATURE_TTL = timedelta(days=2)
FEATURE_SERVICE = "section_classifier_v1"


def definitions(classes: Sequence[str], uri: str = AUTHOR_STATS_URI) -> list:
    """Returns the Feast objects for the classes of the section map and the table at uri: the entity,
    the Delta source, the feature view and the feature service, in apply order."""
    author = Entity(name="author", join_keys=["author_id"], value_type=ValueType.STRING,
                    description="A writer of Newsroom (users.id, a Guardian profile/… tag)")
    source = FileSource(name="author_stats", path=uri, file_format=DeltaFormat(), timestamp_field="event_timestamp",
                        description="features.author_stats, written by build_features of newsroom_cdc_hourly")
    view = FeatureView(
        name="author_stats",
        entities=[author],
        ttl=FEATURE_TTL,
        source=source,
        schema=[
            Field(name="author_id", dtype=String),
            Field(name="author_articles_30d", dtype=Int64),
            *(Field(name=share_column(c), dtype=Float64) for c in classes),
            Field(name="feature_version", dtype=String),
        ],
        description="Author × day: labelled articles of the last 30 days and the share of each class",
    )
    service = FeatureService(name=FEATURE_SERVICE, features=[view],
                             description="The features the section classifier is trained and served with")
    return [author, source, view, service]
