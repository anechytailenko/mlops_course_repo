# .env is optional (CI has none); when present, its variables are exported to every recipe.
-include .env
export

# MLflow on the host (plan 8.1); the second line makes load_model download through the server
# instead of presigned minio:9000 URLs the laptop cannot resolve (Lab 2 gotcha).
MLFLOW_TRACKING_URI ?= http://localhost:5050
MLFLOW_ENABLE_PROXY_MULTIPART_DOWNLOAD ?= false

GO_SERVICE := services/article-service
SIMULATOR := services/newsroom-simulator
GO_MODULES := $(GO_SERVICE) $(SIMULATOR)

.PHONY: idempotency-check setup lint test test-integration up down migrate seed run worker psql openapi docs corpus corpus-add dvc-push dvc-pull dvc-status contract simulate cdc-setup cdc-status cdc-peek cdc-advance cdc-raw cdc-gate-demo lake-history lake-sql feast-apply feast-ls entity-df training-dataset train snapshot snapshot-pull register models trainer-image reproduce

setup:
	uv sync
	for m in $(GO_MODULES); do (cd $$m && go mod download) || exit 1; done

lint:
	uv run ruff check .
	for m in $(GO_MODULES); do \
	  (cd $$m && test -z "$$(gofmt -l .)" || { gofmt -l .; echo "$$m: run gofmt -w"; exit 1; }) || exit 1; \
	  (cd $$m && go vet ./... && go vet -tags integration ./...) || exit 1; \
	  (cd $$m && go run ./cmd/openapi | diff -u api/openapi.yaml - || { echo "$$m/api/openapi.yaml is stale: run make openapi"; exit 1; }) || exit 1; \
	done

test:
	uv run pytest
	for m in $(GO_MODULES); do (cd $$m && go test ./...) || exit 1; done

test-integration: up
	uv run pytest -m integration
	for m in $(GO_MODULES); do (cd $$m && PATH="$(CURDIR)/.venv/bin:$$PATH" go test -count=1 -tags integration ./...) || exit 1; done

# --wait treats a finished one-shot job without dependants as a failure, so minio-buckets runs on its own;
# article-migrate and article-seed start through article-service, which waits for them to succeed;
# airflow-init (db migrate, UI user) likewise starts through the three Airflow services, and mlflow-db
# (role mlflow) through mlflow.
up: trainer-image
	docker compose up -d --wait --build postgres minio article-service suggestion-worker newsroom-simulator newsroom-web airflow-apiserver airflow-scheduler airflow-dag-processor mlflow docker-proxy
	docker compose run --rm minio-buckets

down:
	docker compose --profile docs down

migrate:
	cd $(GO_SERVICE) && go run ./cmd/migrate up

seed:
	cd $(GO_SERVICE) && go run ./cmd/seed

run:
	cd $(GO_SERVICE) && go run ./cmd/article-service

# suggestion-worker from source (idle without CLASSIFIER_URL)
worker:
	cd $(GO_SERVICE) && go run ./cmd/worker

# Guardian days into data/external/guardian (Go newsroom-simulator); without FROM every missing day up to
# yesterday (UTC). Days already present cost no call; _corpus.json records the period.
corpus:
	cd $(SIMULATOR) && CORPUS_ROOT=$(CURDIR)/data/external/guardian \
	  go run ./cmd/newsroom-simulator corpus $(if $(FROM),-from $(FROM)) $(if $(TO),-to $(TO)) $(if $(MAX_CALLS),-max-calls $(MAX_CALLS))

# newsroom-simulator (Go) from source: CMD=load over FROM[..TO] or ALL=1 (LIMIT caps new drafts), or
# CMD=publish (every current draft, true Guardian class; LIMIT caps publications). Logs in as admin.
simulate:
	cd $(SIMULATOR) && CORPUS_ROOT=$(CURDIR)/data/external/guardian SECTION_MAP=$(CURDIR)/configs/section_map.yaml \
	  go run ./cmd/newsroom-simulator $(CMD) $(if $(ALL),-all,$(if $(FROM),-from $(FROM))) $(if $(TO),-to $(TO)) $(if $(LIMIT),-limit $(LIMIT))

# DVC reads S3 credentials from AWS_*; they are taken from MINIO_ROOT_* in .env at run time, never stored.
DVC_S3 = AWS_ACCESS_KEY_ID="$$MINIO_ROOT_USER" AWS_SECRET_ACCESS_KEY="$$MINIO_ROOT_PASSWORD"

# One live call to the Guardian API, checked against the contract of internal/guardian (also run daily by
# guardian-contract.yml).
contract:
	cd $(SIMULATOR) && go test -count=1 -tags contract -run TestYesterdayMatchesTheContract ./internal/corpus -v

corpus-add:
	uv run dvc add data/external/guardian

dvc-push:
	$(DVC_S3) uv run dvc push

dvc-pull:
	$(DVC_S3) uv run dvc pull

dvc-status:
	$(DVC_S3) uv run dvc status --cloud

openapi:
	for m in $(GO_MODULES); do (cd $$m && go run ./cmd/openapi > api/openapi.yaml) || exit 1; done

docs:
	docker compose --profile docs up -d swagger-ui
	@echo "Swagger UI: http://localhost:$${SWAGGER_UI_PORT:-8081}"

psql:
	docker compose exec postgres sh -c 'psql -U "$$POSTGRES_USER" -d newsroom'

# CDC (design 5.2, plan 5.2): role lake_cdc (as POSTGRES_USER) and slot lake_cdc (as the role); idempotent.
cdc-setup:
	uv run python -m news.cdc setup

cdc-status:
	uv run python -m news.cdc status

# Pending pgoutput messages, without consuming them: make cdc-peek [LIMIT=100] [DECODE=1]
cdc-peek:
	uv run python -m news.cdc peek $(if $(LIMIT),--limit $(LIMIT)) $(if $(DECODE),--decode)

# Move the slot past what is pending now (or to TO=<lsn>); the DAG does this after raw is written.
cdc-advance:
	uv run python -m news.cdc advance $(if $(TO),--to $(TO))

# What extract wrote to lake/raw/newsroom: every hour with its row counts, or the changes of HOUR=2026-11-29T15
cdc-raw:
	uv run python -m news.cdc raw $(if $(HOUR),--hour $(HOUR))

# The quality gate failing on purpose: a broken batch in raw/_demo_bad, a DAG run on it, validate red
cdc-gate-demo:
	uv run python -m news.cdc gate-demo

# clean (plan 5.6): the versions of one article (ID=world/2026/...), or a DuckDB query over clean.articles and features.author_stats
lake-history:
	uv run python -m news.cdc history "$(ID)"

lake-sql:
	uv run python -m news.cdc sql "$(Q)"

# Plan 9.2: row counts of one raw hour in raw, clean and features; SAVE= before a rerun, AGAINST= after it (exit 1 if a count changed).
# make idempotency-check HOUR=2026-11-30T18 [SAVE=before.json] [AGAINST=before.json]
idempotency-check:
	uv run python -m news.idempotency --hour $(HOUR) $(if $(SAVE),--save $(SAVE)) $(if $(AGAINST),--against $(AGAINST))

# Feast (plan 6.1): register entity author, feature view author_stats and feature service
# section_classifier_v1 over the Delta table features.author_stats; list what is registered.
feast-apply:
	uv run python -m news.feature_store apply

feast-ls:
	uv run python -m news.feature_store list

# entity_df (plan 6.2): the training examples, one per label; SOURCE=newsroom (clean.articles) or
# corpus (the cold-start set of the Guardian corpus). Prints a summary; nothing is written.
SOURCE ?= newsroom
entity-df:
	uv run python -m news.features.entity_df $(SOURCE) $(if $(AS_OF),--as-of $(AS_OF))

training-dataset:
	uv run python -m news.features.training_dataset $(if $(AS_OF),--as-of $(AS_OF))

MODEL ?= both
# make train [AS_OF=] [MODEL=] [SNAPSHOT=data/training/….dvc] [TRACK=1 [GIT_COMMIT=sha]] (plans 7.4, 8.3)
train:
	uv run python -m news.training.run --model $(MODEL) $(if $(AS_OF),--as-of $(AS_OF)) $(if $(SNAPSHOT),--snapshot $(SNAPSHOT)) $(if $(TRACK),--track)

# DVC snapshot of training_dataset (plan 8.2): data/training/as_of=…parquet, dvc add + push; prints data_version.
snapshot:
	uv run python -m news.training.snapshot export $(if $(AS_OF),--as-of $(AS_OF))

snapshot-pull:
	uv run python -m news.training.snapshot pull $(DVC_FILE)

# The trainer image of the DAG train_classifier (plan 8.5): uv.lock + the code of HEAD; GIT_COMMIT and
# GIT_DIRTY (any change or untracked file, as news.training.tracking.GitState) become the run's lineage.
TRAINER_IMAGE ?= newsroom-trainer:latest
trainer-image:
	docker build -f docker/trainer/Dockerfile -t $(TRAINER_IMAGE) \
	  --build-arg GIT_COMMIT=$$(git rev-parse HEAD) \
	  --build-arg GIT_DIRTY=$$(test -z "$$(git status --porcelain)" && echo false || echo true) .

# MLflow registry (plan 8.4): register the model of a tracked run (nested run tfidf) as a version of
# news-section-classifier; @champion only for the first clean version ≥ baseline + 0.10, else @challenger.
register:
	uv run python -m news.training.registry register $(RUN_ID)

models:
	uv run python -m news.training.registry show

# Reproduce a tracked run from MLflow (plan 8.6): git_commit check, dvc pull of its snapshot, the same
# training, macro-F1 within ±0.01. make reproduce RUN_ID=<nested run> | MODEL=news-section-classifier@champion
reproduce:
	uv run python -m news.training.reproduce $(if $(RUN_ID),--run-id $(RUN_ID)) $(if $(MODEL),--model $(MODEL))
