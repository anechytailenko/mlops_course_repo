# mlops_course_repo

[![lint](https://github.com/anechytailenko/mlops_course_repo/actions/workflows/lint.yml/badge.svg)](https://github.com/anechytailenko/mlops_course_repo/actions/workflows/lint.yml)

Course project for **KSE MLOps — Introduction to MLOps and ML System Design**: a news section classifier inside a small editorial system (Newsroom), driven by The Guardian Open Platform API as synthetic data and developed over five labs.

## Problem

Every article in a newsroom is filed under one section before it is published, and choosing it by hand is a slow, inconsistent routine while topics and vocabulary change every week. This project builds **Newsroom**, a small editorial system in which writers submit articles and editors review and publish them, and puts a classifier inside it: on submit it suggests the section from the text and the author's history, and the editor accepts it in one click or picks another. The editor's choice is the label; the application database keeps only the current state, and every change, including the text, reaches a Delta lakehouse through change data capture from the PostgreSQL write-ahead log, read hourly by Airflow. Real articles from The Guardian Open Platform API drive the system as a synthetic world: a simulator replays them through Newsroom's public API as virtual writers and editors, and the same corpus trains the first model. Success means editors accept at least 85% of the suggestions, model quality is measured on a holdout that editors' trust in the model cannot inflate, and every model can be rebuilt from the repository.

Design document: [`docs/design.md`](docs/design.md).

## Maturity scorecard

| Property | Evidence a reviewer checks | Added in |
|---|---|---|
| Repository reproducible from a clean clone | [CI is green](https://github.com/anechytailenko/mlops_course_repo/actions/workflows/lint.yml); `make setup` and `make lint` succeed on a fresh clone | Lab 1 |
| Design document exists and is current | [`docs/design.md`](docs/design.md) follows the template, every section filled or marked as an assumption | Lab 1 |
| Data versioned | `make dvc-pull` on a clean clone restores the raw Guardian corpus (407 files, 216 MB, `guardian.dvc`) and the training snapshot of model v1 (md5 `74bd8966…`) from the DVC remote on MinIO, without a Guardian key; `dvc status` is up to date ([checked on a clean clone](#data-guardian-corpus-dvc)) | Lab 2 |
| Pipeline idempotent | the hour 2026-11-30T18 of `newsroom_cdc_hourly` run twice: raw 15 919, `clean.articles` 15 919 of 31 838, `author_stats` 102 361 rows in 152 partitions, both times; `make idempotency-check HOUR=… SAVE=/AGAINST=` compares them ([both counts pasted in README](#run-newsroom-locally), paragraph *Idempotency, shown*) | Lab 2 |
| Quality gate present | `make cdc-gate-demo` writes a broken hour (2 lost changes, a renamed column) and runs `newsroom_cdc_hourly` on it: `validate` fails with 4 of 22 bad rows (18.2% > 5%), nothing reaches clean; method, log and the two screenshots (red task, green run graph) in README, paragraph *Quality gate, shown* ([`news.cdc.validate`](src/news/cdc/validate.py)) | Lab 2 |
| Experiments tracked | every training run in MLflow (http://localhost:5050, experiment `news-section-classifier`; `make train TRACK=1` or the DAG `train_classifier`) has parameters, validation and test metrics, `data_version` (md5 of its DVC snapshot, the `.dvc` pointer as an artifact) and `git_commit` + `git_dirty` ([`news.training.tracking`](src/news/training/tracking.py); [design 7.2](docs/design.md#72-experiment-results) lists the run ids of model v1) | Lab 2 |
| Model registered with lineage | `news-section-classifier` version 4 `@champion` carries `data_version` `74bd8966…` and `git_commit` `9f827cba` (`make models`); one command rebuilds it from a clean clone: `make reproduce MODEL=news-section-classifier@champion` gives test macro-F1 0.7933, diff 0.0000 ([Reproduce a run](#reproduce-a-run)) | Lab 2 |

## Quick start

Requirements: Python ≥ 3.12, [uv](https://docs.astral.sh/uv/), Go ≥ 1.26, `make`; Docker for the local services.

```bash
git clone https://github.com/anechytailenko/mlops_course_repo.git
cd mlops_course_repo
make setup    # uv sync: installs the pinned environment from uv.lock
make lint     # uv run ruff check .
```

## Run Newsroom locally

`make up` builds and starts the local stack in Docker Compose and waits until it is healthy (~40 s on empty volumes):

| Service | What it does |
|---|---|
| `postgres` | PostgreSQL 16 with `wal_level=logical` (needed for CDC, design 5.2); the first start creates the databases `newsroom`, `inference`, `airflow`, `mlflow` |
| `minio` | MinIO-compatible object store `pgsty/silo`: S3 API on http://localhost:9000, console on http://localhost:9001 |
| `minio-buckets` | one-shot (`amazon/aws-cli`): creates the buckets `lake`, `dvc`, `mlflow`, `media` if missing ([`docker/minio/create-buckets.sh`](docker/minio/create-buckets.sh)) |
| `article-migrate` | one-shot: goose migrations on `newsroom` |
| `article-seed` | one-shot: users `admin` and `staff` with bcrypt hashes of `ADMIN_PASSWORD` / `WRITER_PASSWORD` (idempotent; a changed password updates the hash) |
| `newsroom-simulator` | the Go simulator's API behind *Publish all* (reachable only through `newsroom-web` under `/simulator/`, Swagger UI at http://localhost:8082/simulator/docs); the corpus is mounted read-only |
| `newsroom-web` | the admin's demo site on http://localhost:8082/ (nginx: static page, API paths forwarded to `article-service`) |
| `suggestion-worker` | every 5 s gives drafts without a suggestion a section from `classifier-service` (idle while `CLASSIFIER_URL` is empty) |
| `article-service` | the Go product API on http://localhost:8080; live Swagger UI at `/docs`, probes `/healthz` and `/ready` |
| `airflow-init` | one-shot: `airflow db migrate` on the database `airflow` and the UI user `admin` with `AIRFLOW_ADMIN_PASSWORD` (FAB keeps only its hash; [`docker/airflow/init.sh`](docker/airflow/init.sh)) |
| `airflow-apiserver` | Airflow 3.3.1 UI and REST API on http://localhost:8083, plus the execution API the tasks report to |
| `airflow-scheduler` | schedules DAG runs and runs their tasks (LocalExecutor) |
| `airflow-dag-processor` | parses `dags/` (mounted read-only) |
| `mlflow-db` | one-shot: the role `mlflow` (password `MLFLOW_DB_PASSWORD`) owns the database `mlflow` and nothing else ([`docker/mlflow/init-db.sh`](docker/mlflow/init-db.sh)) |
| `mlflow` | MLflow 3.16.1 tracking server and model registry on http://localhost:5050 (backend store PostgreSQL `mlflow`, artifacts in the MinIO bucket `mlflow`, proxied by the server) |
| `docker-proxy` | `tecnativa/docker-socket-proxy:v0.4.1`: the Docker API for `train_classifier` (containers and images only), on the internal network `docker-api` shared with `airflow-scheduler` alone; the only holder of `docker.sock` (read-only) |

```bash
cp .env.example .env   # set POSTGRES_USER, POSTGRES_PASSWORD, MINIO_ROOT_USER, MINIO_ROOT_PASSWORD (≥ 8 chars), JWT_SECRET (openssl rand -hex 32), ADMIN_PASSWORD, WRITER_PASSWORD (≥ 8 chars), AIRFLOW_ADMIN_PASSWORD, AIRFLOW_JWT_SECRET (openssl rand -hex 32), AIRFLOW_FERNET_KEY (see .env.example), MLFLOW_DB_PASSWORD (openssl rand -hex 16)
make up                # build and start everything above
make down              # stop (data stays in the volumes pgdata, miniodata and airflowlogs; MLflow keeps runs in pgdata and artifacts in miniodata)
```

**Airflow.** Log in on http://localhost:8083 as `admin` with `AIRFLOW_ADMIN_PASSWORD`. New DAGs start paused. The smoke DAG `hello` has no schedule: unpause it and press *Trigger*; a green run means scheduler, dag-processor, LocalExecutor and the execution API work together (`make test-integration` does the same through the REST API, `tests/integration/test_airflow.py`). A manual run without a logical date has no data interval in Airflow 3 (`None → None` in its log), which is why the pipeline DAGs run on `CronDataIntervalTimetable`. The `cryptography` patch for exit code 132 was not needed: the official image starts on this machine.

**MLflow** (design 6.2, plan 8.1). UI and API on http://localhost:5050 (host port `MLFLOW_PORT`; 5000 is AirPlay Receiver on macOS). The **backend store** is the PostgreSQL database `mlflow` (role `mlflow`, owner of that database only), the **artifact store** the MinIO bucket `mlflow`: the server runs with `--serve-artifacts --artifacts-destination s3://mlflow/`, so clients upload and download over HTTP and need neither MinIO credentials nor the in-compose name `minio:9000`. No local `mlruns/` is used anywhere. `--allowed-hosts` admits `localhost`, `127.0.0.1` and `mlflow` (the name Airflow will use); any other `Host` header gets 403. The Makefile sets `MLFLOW_TRACKING_URI=http://localhost:5050` and `MLFLOW_ENABLE_PROXY_MULTIPART_DOWNLOAD=false` (otherwise `load_model` on the laptop follows presigned `minio:9000` URLs and hangs). Check:

```bash
curl -s http://localhost:5050/health        # OK
set -a; . ./.env; set +a; uv run pytest -m integration tests/integration/test_mlflow_live.py   # a run reads back; its row is in PostgreSQL, its artifact in the bucket
```

Writers are created from Guardian contributors (`profile/…`) when the admin creates their article; the demo logs in only as `admin`. Ids in paths are URL-encoded (`/` → `%2F`). One article from draft to published:

```bash
B=http://localhost:8080; J='Content-Type: application/json'
T=$(curl -s $B/auth/login -H "$J" -d "{\"user_id\":\"admin\",\"password\":\"$ADMIN_PASSWORD\"}" | jq -r .access_token)
A="Authorization: Bearer $T"; ID=science%2F2026%2Fnov%2F20%2Fbrick-wall
curl -s $B/articles -H "$A" -H "$J" -d '{"id":"science/2026/nov/20/brick-wall",
  "author":{"id":"profile/donna-lu","name":"Donna Lu"},"headline":"Scientists talk through a brick wall"}'  # draft
curl -s "$B/articles?status=draft" -H "$A"                                       # the admin's drafts
curl -s "$B/articles/summary" -H "$A"                                            # counts and the period of the article ids (admin)
curl -s -X POST $B/articles/$ID/suggest -H "$A"                                  # the model's section now (503 without classifier)
curl -s -X POST $B/articles/$ID/publish -H "$A" -H "$J" -d '{"final_section":"science-tech"}'  # published: the label
```

**Demo site** (`newsroom-web`): http://localhost:8082/ — log in as `admin` with `ADMIN_PASSWORD`. Tab *In draft* shows the model's suggestion (or "waiting"), a section drop-down, *Publish* and *Ask model now*; tab *Published* lets you correct the section. *Publish all (Guardian section)* starts the same `publish` as a background job of `newsroom-simulator`, with your token, and shows its progress; drafts you made by hand stay drafts.

**Simulator** (`newsroom-simulator`, Go, design F11) replays the Guardian corpus through the same API as the admin:

```bash
make simulate CMD=load FROM=2026-07-01 LIMIT=20        # 20 new drafts of their Guardian authors (a rerun loads the next 20)
make simulate CMD=publish [LIMIT=10]                   # every current draft (= the site button "Publish all")
```

`load` takes only articles first published from 2026-07-01 in one of the 9 classes. `publish` publishes every draft under its true Guardian class, whatever the suggestion; drafts made by hand are not in the corpus and stay drafts. The summary line counts each outcome (`created`, `before_window`, `published`, `no_guardian_label`, …).

Until `classifier-service` exists (`CLASSIFIER_URL` empty), drafts get no suggestion: this is the fallback of design F3. The API contract (8 operations, errors as RFC 9457 problem details) is in [`services/article-service/api/openapi.yaml`](services/article-service/api/openapi.yaml), generated from the Go code.

The `newsroom` database holds only the current state (design 5.2): `users`, `sections` (the 9 classes, seeded), `articles`, `article_assets`. History is not stored there: `articles` has `REPLICA IDENTITY FULL` and the publication `newsroom_cdc` covers `articles`, `users` (without `password_hash`) and `sections`, so CDC can read every change from the WAL.

**CDC slot** (design 5.2, step 5.2). Set `LAKE_CDC_PASSWORD` in `.env` (any long random value, `openssl rand -hex 16`), then:

```bash
make cdc-setup         # role lake_cdc (REPLICATION, SELECT only, no password_hash) as POSTGRES_USER, then slot lake_cdc (pgoutput) as that role
make cdc-status        # position (confirmed_flush_lsn), lag in bytes, WAL status
make cdc-peek          # pending pgoutput messages (lsn, xid, type B/R/I/U/D/C, size) without consuming them
make cdc-peek DECODE=1 # the same, decoded: one line per change (op, table, id, status, sections, body size)
make cdc-advance       # move the slot past what is pending now; the DAG does this only after the whole batch is in raw
```

Edit an article on the demo site, then `make cdc-peek` shows one transaction (`B`, `R`, `U`, `C`); a second peek shows the same; after `make cdc-advance` nothing is pending. With `DECODE=1` the decoder (`news.cdc.PgOutputDecoder`, step 5.3) shows each change with the full row: an update of the status still carries the body, which PostgreSQL left out as unchanged TOAST and the decoder takes from the old row (`REPLICA IDENTITY FULL`); `users` rows never carry `password_hash`. Its unit tests run on real bytes recorded from PostgreSQL 16 (`tests/fixtures/pgoutput/article_life.json`; re-record with `uv run --env-file .env python tests/fixtures/pgoutput/record.py` after a schema change).

**CDC DAG `newsroom_cdc_hourly`** (design 5.2; `extract >> validate >> transform >> load >> build_features >> quality_check`). Unpause it on http://localhost:8083: it catches up hour by hour from 2026-11-29 (`CronDataIntervalTimetable("@hourly")`, one run at a time). **Airflow 3 option chosen:** in Airflow 3 a cron schedule no longer has a data interval (`data_interval_start == data_interval_end`), so the DAG uses `schedule=CronDataIntervalTimetable(...)`: every run has the interval [hour, hour + 1) and every task keys its batch on `data_interval_start`, never on the current time. A run is named after `run_after`, the end of the interval: the hour 18:00–19:00 is `scheduled__…T19:00:00+00:00`. Each run takes the changes committed before its interval end, writes them to `lake/raw/newsroom/<table>/hour=YYYY-MM-DDTHH/changes.parquet` and the hour's manifest, each object once (conditional PUT), and only then advances the slot; the first run also writes the snapshot of the rows that existed before the slot (`…/snapshot/rows.parquet`, op `S`). A rerun of an hour that is in raw reads nothing. The DAGs import `news` from `src/`, mounted into the Airflow containers (`PYTHONPATH`); the image `docker/airflow` is the official one plus `deltalake` and `duckdb` (psycopg 3, pyarrow and boto3 are already there). Publish a few drafts on the demo site, wait for the next hour's run (or clear and rerun it), then:

```bash
make cdc-raw                        # every hour in raw with its row counts, and the snapshot
make cdc-raw HOUR=2026-11-29T15     # the changes of one hour: time, op, table, id, status, sections
make cdc-status                     # the slot moved: nothing pending
```

**Quality gate `validate`** (`news.cdc.validate`) checks the hour's raw rows for what OLTP cannot see: the **schema** contract (expected columns, NOT NULL ones filled, values parse as their types) and **continuity** (per article, `lock_version` starts at 1 and grows by 0 or 1: a jump means a change was lost). More than 5% bad rows fails the task without a retry and nothing reaches clean. To see it fail:

```bash
make cdc-gate-demo   # broken batch in lake/raw/_demo_bad (2 lost edits, users.role renamed); DAG run on it → validate failed, 4 of 22 rows (18.2%)
```

The real raw layer and the slot are not touched by the demo: with the conf `demo_prefix`/`demo_hour`, `extract` returns without reading the slot and `validate` reads `raw/_demo_bad`; every task after it is `upstream_failed`.

**Quality gate, shown** (plan 9.3, 2026-12-01). The method: `news.cdc.demo.BadBatch` writes one hour of 22 changes the way `extract` would, with two breaks a real system can produce and OLTP cannot see:

| Break | Rows | Check that catches it | Real cause it imitates |
|---|---|---|---|
| two articles jump from `lock_version` 1 to 3 | 2 of 20 `articles` | continuity | a change lost between the WAL and raw |
| `users.role` arrives as `user_role` | 2 of 2 `users` | schema (a NOT NULL column missing) | a migration renamed a column without updating the contract |

4 bad rows of 22 = 18.2% > 5%, so the task fails without a retry and nothing reaches clean. Each demo deletes the previous batch under `raw/_demo_bad` and writes the current one, so the gate fails for these two breaks only (a batch left by an older contract had failed on all 22 rows for a missing `replayed`).

```bash
make cdc-gate-demo
# manual__2026-12-01T15:03:56.456305+00:00: failed (expected failed: validate stops the broken batch raw/_demo_bad hour=2026-11-28T12)
# extract=success validate=failed transform, load, build_features, quality_check = upstream_failed
# validate log: rows 22, bad 4, bad_share 0.1818 > 0.05, by_check {continuity: 2, schema: 2}, warnings [users: new columns user_role]
#   articles demo/2026/nov/28/article-0 @ 0/D0000064: lock_version 1 -> 3: a lost change
#   users profile/demo-0 @ 0/D00007D0: missing column role
```

The red task: the demo run `manual__2026-12-01T15:03:56…`, `validate` failed with the gate's message in its log (4 of 22 rows bad, 18.2% > 5%), the tasks after it `upstream_failed` (orange):

![validate failed on the broken batch](docs/screenshots/quality-gate-red.png)

A green run for comparison: an ordinary hourly run on real data, `scheduled__2026-12-01T23:00:00+00:00` (raw hour 2026-12-01T22), all six tasks successful, as are the runs before it in the grid:

![a green run of newsroom_cdc_hourly](docs/screenshots/cdc-run-green.png)

**Clean layer** (`news.cdc.transform`, `news.clean`): `transform` types the hour's `articles` changes into versions, `load` merges them into the Delta table `s3://lake/clean/articles` on (`article_id`, `version_id`). Two clocks (plan 5T): `valid_from` is the event time (`updated_at` of the row, Guardian time for a replayed article) and gives the partition `event_date`, like `date=D` of the corpus; `committed_at` and `ingested_hour` say when the change reached the WAL and which raw hour brought it (or `snapshot`). The table is the history: one row per version, in commit order; `valid_to` is computed from the next version (`LEAD`), the last version is the current state. Edit an article three times on the demo site, wait for the hour's run, then:

```bash
make lake-history ID=world/2026/nov/29/...   # one line per version: valid_from → valid_to, event_date, ingested hour; * marks the current one
make lake-sql Q="SELECT event_date, count(*) AS versions FROM clean.articles GROUP BY 1 ORDER BY 1"
make lake-sql Q="SELECT ingested_hour, count(*) AS versions FROM clean.articles GROUP BY 1 ORDER BY 1"
```

Clear the hour's run in the Airflow UI and run the queries again: the counts are the same (a merge inserts no version twice).

**Features layer** (`news.features`, plan 5.7, 5T): `build_features` runs after `load` in every hour and recomputes the partitions of `features.author_stats` that the hour's new labels touch (a replayed day arrives a day late), the missing ones, and in the run of 23:00–24:00 UTC the new day `event_date = D+1` of the Delta table `s3://lake/features/author_stats` (author × day: `author_articles_30d`, 9 class shares over the author's labelled articles of the last 30 days, `feature_version`; the Feast offline store). A label is the section of an article at `final_at` = publication + 24 h (`news.features.labels`: one label per article, design F4), counted only once `final_at` is before `event_timestamp`; `staff` (articles without a Guardian contributor) gets no row, `feature_version = v2`. After the run of 23:00:

```bash
make lake-sql Q="SELECT event_date, count(*) AS authors, sum(author_articles_30d) AS labelled FROM features.author_stats GROUP BY 1"
```

Clear that run's `build_features` and query again: the same rows.

**Idempotency, shown** (plan 9.2, design 5.2 "Why it is idempotent"): `make idempotency-check` prints the row counts of one raw hour in all three layers; `SAVE=` keeps them before a rerun, `AGAINST=` compares after it (exit 1 if any count changed). The hour 2026-11-30T18 (the replay of 15 919 articles) was run twice on 2026-12-01: in Airflow 3 a run is named after its `run_after`, the end of the interval, so that hour is the run `scheduled__2026-11-30T19:00:00+00:00` (logical date 18:00), and `airflow tasks clear -s 2026-11-30T18:00 -e 2026-11-30T18:00` reran all six tasks green.

```bash
make idempotency-check HOUR=2026-11-30T18 SAVE=before.json
# hour 2026-11-30T18
#   raw                       articles=15919
#   clean.articles            15919 versions ingested this hour, 31838 in total  (Delta version 1)
#   features.author_stats     102361 rows in 152 partitions  (Delta version 1)
docker compose exec airflow-scheduler airflow tasks clear newsroom_cdc_hourly -s 2026-11-30T18:00:00+00:00 -e 2026-11-30T18:00:00+00:00 -y
# rerun: extract, validate, transform, load, build_features, quality_check — success
make idempotency-check HOUR=2026-11-30T18 AGAINST=before.json
# hour 2026-11-30T18
#   raw                       articles=15919
#   clean.articles            15919 versions ingested this hour, 31838 in total  (Delta version 1)
#   features.author_stats     102361 rows in 152 partitions  (Delta version 2)
# identical to before.json: every row count is the same
```

| Layer | First run | Rerun | Why |
|---|---|---|---|
| raw `hour=2026-11-30T18` | 15 919 | 15 919 | written once: `extract` finds the partition and reads nothing from the slot |
| `clean.articles`, ingested this hour / total | 15 919 / 31 838 | 15 919 / 31 838 | merge on the version key inserts nothing (no new Delta commit) |
| `features.author_stats`, rows / partitions | 102 361 / 152 | 102 361 / 152 | the touched partitions are overwritten with the same rows (Delta version 1 → 2) |

**Quality check** (`news.quality`, plan 5.8): the last task, `quality_check`, checks the result after the input gate of `validate`: the hour's raw `articles` changes equal the versions in `clean.articles` with that `ingested_hour` (and the snapshot's), the slot holds under 256 MB of WAL, and in the run of 23:00 `author_stats` has exactly one row with shares summing to 1 for every author with a live article published in the last 30 days. Freshness in hours (from the newest `committed_at`) is logged, not enforced. A failed check fails the run without a retry; the task log shows the numbers, e.g. `reconciliation[2026-11-30T11]: raw 8 versions, clean 8 rows`.

**Feature store** (Feast 0.66, plan 6.1): `feature_repo/` declares entity `author`, feature view `author_stats` (11 features: `author_articles_30d`, 9 class shares, `feature_version`; TTL 48 h) over the Delta table `s3://lake/features/author_stats`, and feature service `section_classifier_v1`. The offline store is Feast's DuckDB store, which reads the Delta log; the default `file` store reads every Parquet file of the folder and returned a stale row after a partition overwrite. `news.feature_store` gives DuckDB the MinIO credentials as an in-memory secret. Registry and online store are local files in `feature_repo/data/` (not in git):

```bash
make feast-apply   # register entity, source, feature view and feature service
make feast-ls      # feature view author_stats: ttl 2 days, 11 features, source s3://lake/features/author_stats
```

**The label is final 24 h after publication** (design F4, plan 5L): during the first 24 h the writer or the admin may correct the section of a published article; at `final_at = published_at + 24 h` it is locked (`newsroom.LabelFinalAfter`), `PATCH /articles/{id}` with a new section answers 409 and `newsroom-web` shows "section final" instead of the picker; the text can still change. A replayed article published in July is final already:

```bash
curl -X PATCH localhost:8082/articles/education%2F2026%2Fjul%2F01%2F… -H "Authorization: Bearer $TOKEN" -H "If-Match: 2" -d '{"section":"politics"}'
# 409 {"detail":"the section is final 24 h after publication: published at 2026-07-01T05:00:26Z"}
```

**Training examples** (`news.features.entity_df`, plan 6.2): `entity_df` has one row per label, before the author features are joined. From the newsroom it is a DuckDB query over `clean.articles` with the label rule of `news.features.labels`: one example per article, the section and text of its last version before `final_at` = publication + 24 h, only articles whose `final_at` has passed; from the Guardian corpus it is the cold-start set (first published 2026-07-01 → 2026-09-30, mapped sections only, the latest `lastModified` per id) with the same columns. Nothing is written:

```bash
make entity-df SOURCE=corpus    # 9846 examples, 1209 authors, 2026-07-01 → 2026-09-30; by label: sport 2650, arts 1529, …
make entity-df SOURCE=newsroom  # every final label in clean.articles (15919 after the replay)
make entity-df SOURCE=newsroom AS_OF=2026-10-01  # model v1: final_at <= as_of, 9722 examples (the 124 published on 30.09 are final only on 01.10)
make entity-df SOURCE=parity    # newsroom vs corpus for July–September: same articles, text_hash, label, author, time
```

**Training dataset, point in time** (`news.features.training_dataset`, plan 6.3): `entity_df(as_of)` with the author features of `features.author_stats` joined by Feast (`get_historical_features`, feature service `section_classifier_v1`): each example gets the latest row of its author with `event_timestamp` ≤ the example's `event_timestamp`, within the TTL of 48 h; one row per example, an example without such a row keeps empty author features. `as_of` is the training time (design 5.4): never later than the last hour loaded into clean (read from the raw manifests), by default that end. Nothing is written (DVC export: plan 8).

```bash
make feast-apply                              # once, registers the definitions
make training-dataset AS_OF=2026-10-01        # model v1
# as_of 2026-10-01 00:00:00+00:00: 9722 examples, 7082 with author features, 2640 without (staff, new author or no row within the TTL)
make training-dataset                         # as_of = end of the last loaded hour
```

Of the 2 640 without author features, 1 026 are `staff`, 268 come before the first `author_stats` row (3 July) and 1 346 are authors with no final label in the 30 days before. The point-in-time rule is tested on the toy example (`tests/unit/test_training_dataset.py`): examples A (asked 27.11 10:06) and B (14:01) lie between the rows of 27.11 and 28.11 and get the earlier one (4 articles, business 0.75), not the row of 29.11, which already counts their own labels; `tests/integration/test_training_dataset_live.py` checks one row per example on MinIO.

**Model input** (`news.features.article_features`, plan 6.4): one function, `article_features()`, turns a `training_dataset` row or a `/v1/classify` body into the 14 model inputs: `text` (headline + standfirst + body[:300], for TF-IDF), `log_wordcount`, `request_hour`, `request_weekday`, `author_articles_30d` and 9 class shares; an author without a row gets 0 and the class prior of the training set (`AuthorDefaults`). `tests/unit/test_article_features.py` asserts that the training row and the request of the same article give identical features and that ids and the label never do. For model v1: 9 722 rows, 0 missing values.

**Time split** (`news.training.split`, plan 7.1): by `published_at`, in whole UTC days, never at random or by a share of rows (design 5.4). Model v1 (`as_of` 2026-10-01): train … → 2026-08-31, validation 09-01 → 09-15, test 09-16 → 09-30: 6 534 / 1 683 / 1 505 examples. A retraining run at `as_of`: test = the 14 days before the day of `as_of`, validation = the 7 days before them, train = everything earlier (at `as_of` 2026-11-30 23:00: 13 746 / 693 / 1 480).

**Keyword baseline** (`news.training.keywords`, plan 7.2): `configs/keyword_lexicon.yaml` lists 20–40 hand-written words and phrases per class; `KeywordClassifier` gives the class with the most whole-word matches in `text` (headline + standfirst + body[:300]), the training prior when nothing matches (the most frequent class, sport). Same interface as the trained model (`fit`, `predict`, `predict_proba`): Strategy. Its metrics on model v1's windows are in the training run below.

**Trained model** (`news.training.tfidf`, plan 7.3): one scikit-learn pipeline, TF-IDF (1–2-grams, sublinear) over `text` plus the 13 standardised numeric features, into a logistic regression; `class_weight` is chosen on the validation window (`tune`). `make_classifier("keyword" | "tfidf")` builds either strategy. Model v1 on the test window: macro-F1 0.793 against 0.588 for the keyword baseline.

**Training run** (`news.training.run.TrainingRun`, `news.training.evaluate`, plan 7.4): one run builds `training_dataset` at `as_of`, splits it (`TimeSplit.for_as_of`), fits `AuthorDefaults` on the train labels only, then fits and scores each classifier on validation and test: macro-F1, accuracy, top-3 coverage, per-class precision / recall / F1 and the confusion matrix (design 5.4 "Offline metric"). Without `TRACK=1` nothing is logged; `SNAPSHOT=data/training/….dvc` trains from a DVC snapshot instead of the lakehouse.

```bash
make train AS_OF=2026-10-01 [MODEL=keyword|tfidf|both]   # about 20 s
# keyword  test: 1505 examples  macro-F1 0.588  accuracy 0.639  top-3 0.836
# tfidf    test: 1505 examples  macro-F1 0.793  accuracy 0.825  top-3 0.946   (class_weight=balanced, validation 0.786 vs 0.782)
# tfidf: test macro-F1 0.793 (< 0.8), +0.205 over keyword (≥ +0.1)
```

**Baseline vs model, model v1** (`as_of` 2026-10-01; train → 2026-08-31, validation 09-01 → 09-15, test 09-16 → 09-30; 6 534 / 1 683 / 1 505 examples, all holdout: no suggestion existed before v1). Full per-class numbers and the main confusions: [design 7.2](docs/design.md#72-experiment-results).

| Model | Validation macro-F1 | Test macro-F1 | Test accuracy | Test top-3 |
|---|---|---|---|---|
| Keyword baseline (hand-written lexicon, no fitting) | 0.584 | **0.588** | 0.639 | 0.836 |
| TF-IDF + logistic regression (`class_weight` balanced, chosen on validation over none: 0.786 vs 0.782) | 0.786 | **0.793** | 0.825 | 0.946 |

Honestly against the targets of design 2: the model beats the rule by +0.205 macro-F1 (target ≥ +0.10) but misses the absolute 0.80 by 0.007; the weakest class is `society` (F1 0.66), mostly confused with `lifestyle`. The target was not tuned away on the test window.

**Training snapshot in DVC** (`news.training.snapshot`, plan 8.2): the exact rows a run trains on, `data/training/as_of=<YYYY-MM-DDTHH>.parquet`, pushed to the DVC remote (`s3://dvc/newsroom` on MinIO). The md5 in its `.dvc` pointer is the **data version** that MLflow records (plan 8.3). The file has no index and no library metadata, so the same rows always give the same bytes; `pull` checks the md5 before the rows are used, and `SnapshotDataset` lets `TrainingRun` train from the snapshot without the lakehouse.

```bash
make snapshot AS_OF=2026-10-01
# as_of 2026-10-01T00:00:00+00:00: 9722 rows -> data/training/as_of=2026-10-01T00.parquet
# data_version (md5) 74bd89661bab2c1a278875b3b67726cc, pointer data/training/as_of=2026-10-01T00.parquet.dvc, pushed
make snapshot-pull DVC_FILE=data/training/as_of=2026-10-01T00.parquet.dvc
# as_of=2026-10-01T00.parquet.dvc: 9722 rows, md5 74bd89661bab2c1a278875b3b67726cc checked
```

Measured 2026-12-01: a second export of the same `as_of` gives the same md5; after deleting the file and its cache object, `snapshot-pull` restores it from MinIO; training v1 from the snapshot gives the same sizes (6 534 / 1 683 / 1 505) and test macro-F1 (tfidf 0.793, keyword 0.588) as from the lakehouse.

**MLflow tracking** (`news.training.tracking`, `news.training.model`, plan 8.3): `make train TRACK=1` exports the snapshot of `as_of`, trains from the file it wrote and logs the run to the experiment `news-section-classifier`: one parent run and a nested run per classifier (`keyword` = baseline, `tfidf` = candidate). Every run carries the tags `git_commit`, `git_dirty`, `data_version` (md5 of the snapshot), `as_of`, `split`, `feature_service`, `feature_version`, `section_map_version` (version:sha256 prefix), `keyword_lexicon_version`; the parent holds the `.dvc` pointer, the report and `AuthorDefaults`; a nested run holds params, validation and test metrics (the model also `baseline_test_macro_f1`, `gain_over_baseline`), confusion matrices (CSV, PNG) and the model as the pyfunc `SectionClassifierModel`: input = the `/v1/classify` body plus the author features, output `{top_section, scores, top3}`, features computed inside by `article_features()`. The commit is `git rev-parse HEAD`, or `GIT_COMMIT` / `--git-commit` (must equal HEAD when the repository is there); a run without a commit is refused; `git_dirty` records whether the working tree was exactly that commit.

```bash
make train AS_OF=2026-10-01 TRACK=1 [GIT_COMMIT=<sha>]
# MLflow: parent run <id>, data_version 74bd89661bab2c1a278875b3b67726cc, git_commit <HEAD>
#   keyword: run <id>, model models:/m-…
#   tfidf: run <id>, model models:/m-…
```

Measured 2026-12-01 for model v1: the run read back from the server has every tag above, tfidf `test_macro_f1` 0.793, `gain_over_baseline` 0.205; the artifacts are in the bucket `mlflow`; the model loaded with `mlflow.pyfunc.load_model` from the laptop gives test macro-F1 0.793 on the snapshot's test rows. The first tracked runs were deleted on 2026-12-01: their commit had been rewritten, so they could no longer be rebuilt from git; the runs of model v1 that count are those of the DAG below (commit `9f827cba`). `git_dirty` is true when a tracked file is changed or a file git does not ignore is untracked (a module the code imports but the commit lacks); ignored files (`.env`, snapshot data) do not count.

**Model registry** (`news.training.registry.ModelRegistry`, plan 8.4): `make register RUN_ID=<nested run tfidf>` registers the run's pyfunc as a version of `news-section-classifier` and copies its lineage onto the version (`run_id`, `git_commit`, `git_dirty`, `data_version`, `as_of`, `feature_service`, `section_map_version`, `test_macro_f1`, `baseline_test_macro_f1`, `gain_over_baseline`). The alias: `@champion` only for the first version that beats the keyword baseline by ≥ 0.10 (design 5.4, condition 4) and was trained from a clean commit; every other version `@challenger`. Moving `@champion` later is a human decision (design 5.5). Registering a run twice changes nothing; a baseline run is refused.

```bash
make register RUN_ID=<nested run tfidf>
# news-section-classifier v4 @champion: first version, gain over the baseline 0.205 ≥ 0.1, clean commit
make models
# news-section-classifier v4 @champion  run bf41cec9c3e94407b27f25b95dca2c27  as_of 2026-10-01T00:00:00+00:00  data_version 74bd89661bab2c1a278875b3b67726cc  git_commit 9f827cba  test_macro_f1 0.7933  gain 0.2051
```

Measured 2026-12-01: `mlflow.pyfunc.load_model("models:/news-section-classifier@champion")` on the laptop gives test macro-F1 0.793 on the snapshot's test rows.

**Training DAG** (`dags/train_classifier.py`, plan 8.5): every Monday at 02:00 UTC, or by hand with the parameter `as_of`, `resolve_as_of → wait_for_load → snapshot → train_and_log → register`. The sensor `wait_for_load` (reschedule, in the Airflow image) waits until the lakehouse is loaded up to `as_of` (`news.features.loaded`); the other three run the commands above (`snapshot export`, `run --track --snapshot`, `registry register`, each with `--json`) in the **trainer image** through `DockerOperator`. The image (`docker/trainer`, `make trainer-image`, part of `make up`) is `python:3.13.7-slim` with `uv sync --frozen` from `uv.lock`: exactly the environment of `make train`, the code of `HEAD`, and `GIT_COMMIT` / `GIT_DIRTY` of the build baked in as the run's lineage (an image built from a working tree with changes trains `git_dirty=true` runs, which never become `@champion`). Its tasks share the volume `newsroom-training` (`data/training`) and pass only small JSON values through XCom (`as_of`, `dvc_file`, `data_version`, run ids, version); building and exporting `training_dataset` is one task, because a DataFrame does not cross containers. MinIO credentials go as `private_environment` (never rendered or stored). Airflow reaches Docker only through `docker-proxy`; its containers section also covers `exec`, which the proxy cannot split off, so the proxy sits on an internal network with `airflow-scheduler` alone.

```bash
make up                                   # builds newsroom-trainer:latest first (about 2 min the first time; the venv is 1.4 GB)
docker compose exec airflow-scheduler airflow dags unpause train_classifier
docker compose exec airflow-scheduler airflow dags trigger train_classifier --conf '{"as_of": "2026-10-01"}'
```

Measured 2026-12-01, image built from commit `9f827cba` (`GIT_DIRTY=false`): the manual run with `as_of` 2026-10-01 read the same snapshot as `make train` (9 722 rows, `data_version` `74bd8966…`), logged tfidf validation 0.786 / test 0.793 / gain +0.205 (parent run `d97931a01b9e4ddda60551ea4b3a6310`, tfidf `bf41cec9c3e94407b27f25b95dca2c27`, keyword `0dcb37e1d07e4961815fb04e1f515fce`) and registered it as **version 4 `@champion`**: model v1 is released by the DAG; `models:/news-section-classifier@champion` loaded on the laptop gives test macro-F1 0.793. Versions 1–3 (the first runs, at a commit that was later rewritten) were deleted. A scheduled run (2026-11-30 02:00, image of an earlier, uncommitted state) showed the retraining path: 15 860 examples, split → 11-08 / 11-09 → 11-15 / 11-16 → 11-29, tfidf test 0.784, +0.196 over keyword; it was deleted with them and runs again next Monday.

**Clean run, the evidence that newsroom looks like the Guardian API** (plan 5T, T6, 2026-11-30): *Init OLTP* (15 919 drafts, `created_at` = Guardian first publication − 1 h, 2026-06-30 → 2026-11-29), *Init lakehouse* (the first hourly run takes them as the snapshot), *Publish all* (15 919 publications at Guardian time, committed in one hour). The next run of `newsroom_cdc_hourly` loaded the 15 919 versions into 153 `event_date` partitions of `clean.articles` and recomputed 152 partitions of `author_stats` (2026-07-02 → 2026-11-30: 108 authors on 2 July, 738 on 1 August); `quality_check` passed on all of them. Then:

```bash
make entity-df SOURCE=parity
# {'newsroom': 9846, 'corpus': 9846, 'same': 9846, 'only_newsroom_count': 0, 'only_corpus_count': 0, 'different_count': 0}
make lake-sql Q="SELECT event_date, count(*) AS authors FROM features.author_stats GROUP BY 1 ORDER BY 1 LIMIT 3"
```

`tests/integration/test_entity_df_parity_live.py` asserts the same parity.

**Rebuild of `author_stats` as v2** (plan 5L, L6, 2026-11-30): after the 24 h label rule, the prefix `features/author_stats` was deleted on MinIO and `build_features` of the last hourly run was cleared (Airflow REST `clearTaskInstances`); as every partition was missing, the run rewrote all of them: 151 partitions (2026-07-03 → 2026-11-30: the first label is final on 2 July), 101 667 rows, all `feature_version = v2`, no `staff` row, 732 authors on 1 October. Parity stays 9846 = 9846. The cleared `quality_check`, run 20 minutes after its hour, failed only on `slot_lag` (326 MB of WAL written since the slot's last advance at the end of the hour, while tests ran against the stack); the next scheduled run advanced the slot and passed.

 The slot keeps the WAL until it is advanced (at most `max_slot_wal_keep_size = 1GB`), so keep `newsroom_cdc_hourly` unpaused: every run advances it, also in an hour without changes; `SELECT * FROM pg_replication_slots` in `make psql` shows it too.

Other commands:

```bash
make test              # Python and Go unit tests (no services needed)
make test-integration  # also the tests that need PostgreSQL and MinIO (starts the stack first)
make run               # article-service from source; with make up running: make run HTTP_ADDR=:8090
make migrate           # goose up on database newsroom, from source
make seed              # demo users, from source
make psql              # psql shell on database newsroom
make cdc-setup / cdc-status / cdc-peek / cdc-advance / cdc-raw / cdc-gate-demo  # CDC role, slot, raw layer, quality gate demo
make lake-history ID=… / lake-sql Q=…  # clean.articles and features.author_stats through DuckDB
make openapi           # regenerate api/openapi.yaml after an API change (make lint fails if it is stale)
make docs              # Swagger UI over the committed openapi.yaml at http://localhost:8081
```

## Reproduce a run

`make reproduce` rebuilds a tracked model run from its MLflow record alone (`news.training.reproduce`, plan 8.6, design 6.4) and never reads the lakehouse:

1. the run: `RUN_ID=<nested model run>`, or `MODEL=news-section-classifier@champion` (alias → version → the run it was registered from);
2. the code: `git_commit` of the run must be in the repository (a rewritten or unfetched commit is an error); HEAD at another commit or a changed working tree is a warning that names the `git checkout` to run;
3. the data: the `.dvc` pointer logged on the parent run must name the run's `data_version`; `dvc pull` restores the snapshot from the DVC remote and its md5 is checked;
4. the training: the same `TrainingRun` on that snapshot, with the run's `as_of` (hence the same windows) and seed;
5. the comparison: validation and test macro-F1 against the recorded values, **tolerance ±0.01**, and `class_weight`, `C`, `max_features`, `seed` equal. The new run is logged with the tags `reproduces=<run_id>` and `reproduced=true|false`; `ModelRegistry` never registers it.

Exit code 0: reproduced; 1: outside the tolerance or other parameters; 2: cannot reproduce (unknown commit, a pointer of other data, a snapshot whose md5 differs). In practice the difference is 0: the snapshot has the same bytes, `uv.lock` pins every library and the model is fitted with a fixed seed.

From a clean clone, with the services of `make up` running (measured 2026-12-01):

```bash
git clone --branch lab-2 https://github.com/anechytailenko/mlops_course_repo.git && cd mlops_course_repo
cp /path/to/your/.env .env      # the same credentials as the running stack
make setup
make reproduce MODEL=news-section-classifier@champion
# run bf41cec9c3e94407b27f25b95dca2c27 (tfidf), as_of 2026-10-01T00:00:00+00:00, data_version 74bd89661bab2c1a278875b3b67726cc, git_commit 9f827cba
# warning: HEAD is d867166a, the run used 9f827cba: git checkout 9f827cba rebuilds its exact code
#   validation_macro_f1  recorded 0.7860  reproduced 0.7860  diff +0.0000
#   test_macro_f1        recorded 0.7933  reproduced 0.7933  diff +0.0000
#   class_weight         recorded balanced  reproduced balanced
#   C                    recorded 1.0  reproduced 1.0
#   max_features         recorded 50000  reproduced 50000
#   seed                 recorded 0  reproduced 0
# reproduced within ±0.01; logged as run c44116439b3c446b9fc5c1a93ad6b87f
```

The clone had no snapshot: `dvc pull` fetched `data/training/as_of=2026-10-01T00.parquet` (23.3 MB, md5 `74bd8966…`) from MinIO. The warning is expected, because `make reproduce` itself was committed after the champion. Following it, `git checkout 9f827cba` and `make train MODEL=tfidf SNAPSHOT=data/training/as_of=2026-10-01T00.parquet.dvc` on the champion's exact code gave the same validation 0.786 / test 0.793.

## Data: Guardian corpus (DVC)

The Guardian corpus is an external source, kept outside the lakehouse (whose raw layer `raw/newsroom` is filled by CDC from Newsroom). It is every Guardian article whose **last modification** fell on day D (UTC), one partition per day: `data/external/guardian/date=D/page-N.json` holds the API response exactly as received, `_manifest.json` records the query (without the key), `fetched_at`, article counts and the sha256 of each page. A partition is written once; downloading a day that exists makes no API call.

| | |
|---|---|
| Versioned with | DVC 3.67.1; one pointer file for the whole corpus, [`data/external/guardian.dvc`](data/external/guardian.dvc) |
| Remote | S3-compatible: MinIO bucket `dvc`, prefix `newsroom` (`.dvc/config`; credentials come from `MINIO_ROOT_*` in `.env` at run time and are never stored) |
| Data version | the `md5` in `guardian.dvc` for the corpus; a training run records the md5 of its own snapshot `data/training/as_of=….parquet.dvc` as `data_version` (see [Reproduce a run](#reproduce-a-run)) |

```bash
make up                                   # MinIO with the dvc bucket
make dvc-pull                             # restores every pointer in git: the corpus and the training snapshots
uv run dvc status                         # "Data and pipelines are up to date." = files match the pointers
```

**Checked on a clean clone** (2026-12-01, branch `lab-2` from GitHub, `.env` holding only `MINIO_ROOT_USER` and `MINIO_ROOT_PASSWORD`: no Guardian key, no other secret), with MinIO of `make up` running:

```bash
git clone --branch lab-2 https://github.com/anechytailenko/mlops_course_repo.git && cd mlops_course_repo
# before: data/external holds only guardian.dvc, data/training only as_of=2026-10-01T00.parquet.dvc
make dvc-pull                             # 10 s
# A       data/external/guardian/
# A       data/training/as_of=2026-10-01T00.parquet
# 409 files fetched and 408 files added
uv run dvc status
# Data and pipelines are up to date.
make snapshot-pull DVC_FILE=data/training/as_of=2026-10-01T00.parquet.dvc
# as_of=2026-10-01T00.parquet.dvc: 9722 rows, md5 74bd89661bab2c1a278875b3b67726cc checked
```

The corpus came back whole: 407 files, 216 MB, the days `date=2026-07-01` … `date=2026-11-29` (152 partitions) and `_corpus.json`, identical file by file to the working repository (`diff -rq`); the snapshot of model v1 came back with the md5 its MLflow runs record as `data_version`.

Corpus versions (each new version only adds days; the version is the `md5` in `guardian.dvc` of a commit, checksum of the whole folder):

| Days | Articles | First published in the cold-start window (2026-07-01 → 2026-09-30) | Files, size | `md5` of `guardian.dvc` |
|---|---|---|---|---|
| 2026-07-01 → 2026-11-26 (149) | 33 865 | 15 824 | 221.7 MB | `ec4e7b5757cdcb1347b5b37464f35454.dir` |
| **2026-07-01 → 2026-11-29 (152), current, pushed** (committed in `9f827cba`) | 34 365 | 15 824 | 407 files, 225.8 MB | `d8067229f3f11f9954f6845ecda6b521.dir` |

**Size and sampling.** The corpus is slightly above the 200 MB guideline (225.8 MB) and is **not sampled**: the pages are kept exactly as the API returned them, so every article stays available to the simulator and to training. 25% of the articles were first published before the window (an article lies in the partition of its last edit); they stay in the raw pages and are skipped by the simulator and by training.

Adding days: `make corpus` downloads every missing day up to yesterday (UTC), or `make corpus FROM=… TO=…` a range; both stay within `MAX_CALLS` (default 300) of the 500/day API quota, and days already present cost no call. The downloader is the Go `newsroom-simulator corpus`; it updates `data/external/guardian/_corpus.json` (period, missing days, articles, last run). Then `make corpus-add`, `make dvc-push`, and commit `data/external/guardian.dvc`.

From the demo site: **Update Guardian data** (admin page, needs `GUARDIAN_API_KEY` in `.env`) runs the same update inside `newsroom-simulator`, then `dvc add` and `dvc push` to MinIO; the line above the button shows the period, missing days and DVC version (`GET /simulator/status`). Drafts are not touched. Commit the changed `data/external/guardian.dvc` afterwards. **Sync OLTP** then creates a draft, through the API as the admin, for every corpus article the newsroom database does not hold yet (published articles and existing drafts are left as they are), so the *Newsroom database* line catches up with the corpus line. All three buttons sit in the **Data** panel at the top of the admin page, with both periods and a line saying whether the database covers the corpus; one job runs at a time, so the buttons are locked while it runs. **Init OLTP** empties the newsroom database (every article and writer; `admin` and `staff` stay) and then syncs; the lakehouse keeps its history and sees the deletes as ordinary changes. **Init lakehouse** (the *Lakehouse* line shows the latest run of `newsroom_cdc_hourly`) triggers the Airflow DAG `lakehouse_init`: `pause_cdc → reset_scheduler → reset_slot → purge_lake → resume_cdc` deletes every run of `newsroom_cdc_hourly`, recreates the slot `lake_cdc` and deletes `raw/newsroom`, `staging`, `clean` and `features` in the bucket `lake`; unpaused without runs, the DAG catches up from its `start_date` and its first run takes a new snapshot. A clean start is *Init OLTP*, then *Init lakehouse*. Both work only with `ALLOW_RESET=true` in `.env` (off by default, local demo only) and ask you to type `init` first. On a fresh clone with an empty `data/external/guardian`, the container runs `dvc pull` at start.

**Daily download** (plan 5.10): the Airflow DAG `guardian_corpus_daily` runs every day at 01:00 UTC (`catchup=False`, one run fills every missing day). `update_corpus` logs in as the admin and starts the same job as *Update Guardian data* in `newsroom-simulator` (`news.simulator_client`), follows it and logs its counts (`api_calls`, `days_written`, `dvc_pushed`); `check_corpus` fails the run unless the corpus reaches the day before the run without missing days; `replay_day` then runs *Sync OLTP* and *Publish all*, so the new day becomes drafts and publications of the newsroom. The Guardian key never reaches Airflow.

**Replay keeps the Guardian time** (plan 5T): `newsroom-simulator` creates each draft at `firstPublicationDate` − 1 h and publishes it at `firstPublicationDate` (`created_at` and `published_at` of the API, admin only; the rows have `replayed = true`), so the newsroom looks like the Guardian API on the event-time axis:

```bash
make simulate CMD=load FROM=2026-07-01 TO=2026-07-01 LIMIT=3 && make simulate CMD=publish LIMIT=3
make psql <<<"select id, created_at, published_at from articles where replayed"
# environment/2026/jul/01/ocean-surface-…  2026-07-01 01:00:22+00  2026-07-01 02:00:22+00
``` Unpause the DAG once in the Airflow UI; commit the changed `data/external/guardian.dvc` afterwards.

## Continuous integration

Every push and pull request runs the workflow [`.github/workflows/lint.yml`](.github/workflows/lint.yml) on a clean `ubuntu-latest` runner:

| Step | What it does |
|---|---|
| `actions/checkout@v4` | Checks out the repository |
| `astral-sh/setup-uv@v5` | Installs uv |
| `actions/setup-go@v5` | Installs the Go version named in `services/article-service/go.mod` (both Go modules use it) |
| `make setup` | Recreates the exact environment from `pyproject.toml`, `uv.lock` and `.python-version` |
| `make lint` | Runs ruff over the Python code; `gofmt` and `go vet` over `article-service` and `newsroom-simulator`; checks that each `api/openapi.yaml` matches its Go code. Any error fails the run |
| `make test` | Runs the unit tests: pytest and `go test ./...`. Tests that need PostgreSQL skip (Python) or are not built without the `integration` tag (Go), so CI needs no services and no secrets |

A green badge above means a fresh clone can be set up, linted and unit-tested. The integration tests run locally with `make test-integration`.

**Guardian contract check.** A second workflow, [`.github/workflows/guardian-contract.yml`](.github/workflows/guardian-contract.yml), runs once a day (06:17 UTC) and by hand (*Run workflow* on the Actions tab), never on push or pull requests. It makes one live `/search` call (yesterday's corpus query, 50 articles) and checks the response against the contract in `services/newsroom-simulator/internal/guardian`: the envelope, the article keys and types, the fields the corpus code needs, UTC timestamps inside the asked day, and the share of usually present fields. The unit tests hold the saved fixture to the same contract, so a red run means the API changed and the fixtures are stale. It needs the secret `GUARDIAN_API_KEY` of the environment `guardian`, which only `main` may use (Settings → Environments), so a workflow pushed on another branch cannot read the key; locally `make contract` uses the key from `.env`.

Check runs: the **Actions** tab on GitHub, or from the terminal:

```bash
gh run list --workflow lint.yml   # recent runs and their status
gh run watch                      # follow the current run
gh run view --log-failed          # logs of failed steps
```

## Pre-commit

The same linter runs locally before each commit, so errors are caught before CI. The hook in [`.pre-commit-config.yaml`](.pre-commit-config.yaml) calls `uv run ruff check`, so it uses the ruff version pinned in `uv.lock`, the same one CI uses.

```bash
uv run pre-commit install          # once per clone
uv run pre-commit run --all-files  # run manually on all files
```

## Repository layout

```
.github/workflows/lint.yml   # CI: make setup, make lint, make test on push and PR
.pre-commit-config.yaml      # ruff before each commit
Makefile                     # setup, lint, test, up, down, run, migrate, seed, openapi, docs, psql
docker-compose.yml           # PostgreSQL 16 (wal_level=logical), MinIO, the Go services, Airflow 3.3.1, Swagger UI
docker/postgres/initdb/      # creates the four databases on first start
docker/minio/                # creates the four buckets
docker/airflow/init.sh       # airflow db migrate and the UI user from .env
docker/mlflow/                # MLflow image (psycopg2, boto3) and the role and database mlflow
docker/trainer/              # the trainer image of train_classifier: uv.lock + the code of one commit (make trainer-image)
dags/                        # Airflow DAGs: hello (smoke test), newsroom_cdc_hourly (CDC → lakehouse), lakehouse_init (reset), guardian_corpus_daily (corpus download and replay), train_classifier (weekly training in the trainer image)
services/article-service/    # Go product service (design 6.2):
  cmd/                       #   article-service, migrate, seed, openapi
  internal/newsroom/         #   domain: statuses, transitions, access policy
  internal/store/            #   PostgreSQL repository (pgx), optimistic locking
  internal/service/          #   use cases: policy + state machine + repository + classifier
  internal/api/              #   HTTP contract (Huma), JWT middleware, handlers, probes
  internal/auth, classifier, config, seed, migrate, testdb
  migrations/                #   goose SQL, embedded in the binary
  api/openapi.yaml           #   generated contract
  Dockerfile                 #   distroless image with the three commands
services/newsroom-simulator/ # Go simulator (design F11): load, publish, corpus, serve (/simulator/ API, jobs)
  internal/                  #   sections, corpus, guardian, dvc, articleapi, airflow, replay, jobs, api, app, config
  api/openapi.yaml           #   generated contract
  Dockerfile                 #   Go binary on python:3.13-slim with DVC (dvc/requirements.txt)
services/newsroom-web/       # admin demo page + nginx (proxies to both Go services)
src/news/                    # Python package: ML and data code
  cdc/                       #   CDC: Lsn, ReplicationSlot, PgOutputDecoder, CdcRole, TableSnapshot, RawChangeWriter, CdcExtractor; python -m news.cdc
  lake.py                    #   S3Store: the bucket lake on MinIO, write-once PUT; Delta storage options
  delta.py                   #   PartitionedDeltaTable: overwrite one partition (replaceWhere)
  clean.py                   #   clean.articles (Delta) and the DuckDB catalog
  features/                  #   labels (the label rule), author_stats (build_features)
  quality.py                 #   quality_check: raw = clean, slot lag, author_stats coverage
  idempotency.py             #   make idempotency-check: row counts of one hour in raw, clean, features, before and after a rerun
  lake_reset.py              #   the steps of the DAG lakehouse_init (Init lakehouse)
  simulator_client.py        #   newsroom-simulator for guardian_corpus_daily
  feature_store.py           #   Feast over the lakehouse (DuckDB offline store, MinIO secret); features/definitions.py
                             #   features/entity_df.py: training examples from clean.articles or the corpus
                             #   features/training_dataset.py (Feast point-in-time join), loaded.py (how far the lake is loaded),
                             #   article_features.py and names.py (the model input, shared by training and serving)
  training/                  #   split, keywords (baseline), tfidf, classifiers (factory), evaluate, run (TrainingRun, make train),
                             #   snapshot (DVC), model (pyfunc), tracking (MLflow), registry (aliases), reproduce (make reproduce)
feature_repo/                # feature_store.yaml, features.py (for the feast CLI); data/ is generated
tests/unit, tests/integration
pyproject.toml, uv.lock      # dependencies and pinned versions
.python-version              # Python version used by uv
```
