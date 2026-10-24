# The trainer image (design 6.2 train_classifier; plan 8.5): exactly the environment of make train
# (uv.lock), the code of one commit and nothing else. The DAG train_classifier runs it through
# DockerOperator, so Airflow's own environment never mixes with Feast, MLflow and scikit-learn.
# Build with make trainer-image: GIT_COMMIT and GIT_DIRTY of the build become the lineage tags of
# every run the image trains (news.training.tracking.GitState reads them; there is no .git inside).
# Build context: the repository root (see .dockerignore: no .env, no data, no .venv).
FROM ghcr.io/astral-sh/uv:0.11.7 AS uv

FROM python:3.13.7-slim-bookworm
COPY --from=uv /uv /usr/local/bin/uv
ENV UV_COMPILE_BYTECODE=1 \
    UV_LINK_MODE=copy \
    UV_PYTHON_DOWNLOADS=never \
    UV_PROJECT_ENVIRONMENT=/opt/venv \
    PATH=/opt/venv/bin:$PATH \
    PYTHONUNBUFFERED=1 \
    MLFLOW_DISABLE_AGENT_HINT=1
WORKDIR /app
COPY pyproject.toml uv.lock .python-version README.md ./
# The uv cache is a BuildKit cache mount: downloads survive a failed build (a slow or flaky network
# resumes where it stopped) and later builds reuse them; it never enters the image.
RUN --mount=type=cache,target=/root/.cache/uv \
    UV_CONCURRENT_DOWNLOADS=4 UV_HTTP_TIMEOUT=300 uv sync --frozen --no-dev --no-install-project
COPY src src
COPY configs configs
COPY feature_repo feature_repo
COPY .dvc/config .dvc/config
COPY .dvcignore .dvcignore
# The project itself (editable, so news finds configs/ next to src/); DVC without git, its remote
# endpoint inside compose; the Feast registry from feature_repo/ (definitions only, no MinIO call).
RUN --mount=type=cache,target=/root/.cache/uv uv sync --frozen --no-dev \
 && dvc config --local core.no_scm true \
 && dvc remote modify --local minio endpointurl http://minio:9000 \
 && MINIO_ROOT_USER=build MINIO_ROOT_PASSWORD=build python -m news.feature_store apply \
 && useradd --create-home --uid 1000 trainer \
 && mkdir -p data/training \
 && chown -R trainer /app
USER trainer
ARG GIT_COMMIT
ARG GIT_DIRTY=unknown
ENV GIT_COMMIT=${GIT_COMMIT} \
    GIT_DIRTY=${GIT_DIRTY}
LABEL org.opencontainers.image.title="newsroom-trainer" \
      org.opencontainers.image.revision="${GIT_COMMIT}"
CMD ["python", "-m", "news.training.run", "--help"]
