"""The logged model: a fitted section classifier as an MLflow pyfunc (design 5.3 "Training/serving skew
guard", 6.2 classifier-service; plan 8.3).

SectionClassifierModel holds what serving needs besides the code: the fitted classifier (keyword rule
or TF-IDF pipeline), the AuthorDefaults fitted with it and the classes. Its input is the body of
POST /v1/classify (headline, standfirst, body, requested_at) plus the author features read from the
online store (author_articles_30d, author_class_share_30d_<class>; empty for an author without a
row). It computes the model input with article_features(), the same function training used, so
classifier-service (Lab 4) never computes features itself. The output is one row per request:
top_section, scores (class -> probability) and top3.
"""

from collections.abc import Sequence

import mlflow
import numpy as np
import pandas as pd

from news.features.article_features import (
    ArticleInput,
    AuthorDefaults,
    article_features,
    feature_names,
)
from news.features.names import COUNT_FEATURE, share_column

REQUEST_FIELDS = ("headline", "standfirst", "body", "requested_at")
TOP_K = 3


def request_columns(classes: Sequence[str]) -> list[str]:
    """Returns the input columns of the model: the request fields and the author features."""
    return [*REQUEST_FIELDS, COUNT_FEATURE, *(share_column(c) for c in classes)]


def requests_from_examples(examples: pd.DataFrame, classes: Sequence[str]) -> pd.DataFrame:
    """Returns training_dataset rows as model input: the model was asked at event_timestamp."""
    frame = examples.rename(columns={"event_timestamp": "requested_at"})
    frame = frame.assign(requested_at=pd.to_datetime(frame["requested_at"], utc=True).map(lambda t: t.isoformat()))
    return frame[request_columns(classes)].reset_index(drop=True)


class SectionClassifierModel(mlflow.pyfunc.PythonModel):
    """pyfunc wrapper: request rows -> article_features() -> classifier -> top_section, scores, top3."""

    def __init__(self, classifier: object, defaults: AuthorDefaults) -> None:
        """Takes a fitted classifier (predict_proba, classes) and the AuthorDefaults fitted with it."""
        self.classifier = classifier
        self.defaults = defaults
        self.classes = list(classifier.classes)

    def features(self, requests: pd.DataFrame) -> pd.DataFrame:
        """Returns the model input of every request row, through article_features."""
        rows = requests.to_dict("records")
        return pd.DataFrame([article_features(ArticleInput.from_request(r), r, self.defaults) for r in rows],
                            columns=feature_names(self.defaults.classes))

    def predict_proba(self, requests: pd.DataFrame) -> np.ndarray:
        """Returns the probabilities (rows × classes, in the order of classes) of the request rows."""
        return self.classifier.predict_proba(self.features(requests))

    def predict(self, context: object, model_input: pd.DataFrame, params: dict | None = None) -> pd.DataFrame:
        """Returns one row per request: top_section, scores and the three most probable classes."""
        proba = self.predict_proba(pd.DataFrame(model_input))
        order = np.argsort(-proba, axis=1, kind="stable")
        return pd.DataFrame({
            "top_section": [self.classes[row[0]] for row in order],
            "scores": [{c: float(p) for c, p in zip(self.classes, row, strict=True)} for row in proba],
            "top3": [[self.classes[i] for i in row[:TOP_K]] for row in order],
        })
