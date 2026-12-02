# Design document: Newsroom, an editorial system with section suggestions

| | |
|---|---|
| Course | KSE MLOps — Introduction to MLOps and ML System Design |
| Use case | Dynamic news classification (Lab 1, Appendix 1), built into a small editorial system |
| Data source | Our own application database (articles, publishing decisions); The Guardian Open Platform Content API as the synthetic world that drives it |
| Status | Lab 2 — revised design (2026-11-24): Newsroom replaces the Lab 1 Guardian-poller design (7.1); simplified 2026-11-28 to two roles and two statuses |
| Template | [eugeneyan/ml-design-docs](https://github.com/eugeneyan/ml-design-docs) |

Statements marked **Assumption:** are decisions taken without confirmed facts. Each one names what will confirm or replace it.

**What changed since Lab 1.** In Lab 1 the system classified Guardian articles it could only observe after publication, and the editor's decision was emulated by a 24 h label delay. In this revision the system is **Newsroom**: a small editorial application (CMS) of our own. The classifier is part of that product: it suggests a section for every draft, and the section chosen at publication is the label. The Guardian API no longer feeds the product directly. It supplies a corpus of real articles that `newsroom-simulator` loads through Newsroom's public API as drafts of their Guardian authors and then publishes. **Simplified on 2026-11-28:** two roles (`writer`, `admin`) instead of writers, editors and readers; two statuses (`draft`, `published`) instead of a review queue; Guardian ids used directly as the keys of articles and writers, with no separate `external_ref` (7.1). The section headings and their numbers are those of Lab 1.

---

## 1 Overview

Every article in a newsroom is filed under one section (politics, sport, arts, business, …) before it is published. **Newsroom** is a small editorial system in which an article is a draft until it is published under a section. The purpose of the ML system is to **take the routine of filing off the person who publishes**: a background worker, `suggestion-worker`, finds every draft without a suggestion and asks `classifier-service` for its section from the text and the author's recent history (the admin can also ask for one draft at once), and the publisher accepts the suggestion in one click or picks another section. The chosen section is stored with the article and becomes the label for the next model, so the product creates its own training data. The application database keeps only the current state of each article; every committed change, including the text, reaches the lakehouse through log-based change data capture (CDC) from the PostgreSQL write-ahead log, read by Airflow every hour, and the training sets, monitoring tables and features are built from there. Because nobody writes real articles in a course project, `newsroom-simulator` loads real Guardian articles through the public API of Newsroom as drafts of their Guardian authors (a writer is created the first time an author appears), publishes them with the Guardian's own section (sometimes, like a real person, accepting a wrong suggestion), and later replays the Guardian's edits. One `admin`, the demo user, can open any draft, ask the model for its section, see the suggestion and publish it with the same or another section. The desired outcome is that at least 85% of the suggestions are kept, that the model's quality is measured honestly despite publishers being influenced by the suggestion, and that any model can be rebuilt from the repository.

---

## 2 Motivation

**Who consumes the predictions.**
- *The publisher, the main beneficiary.* Whoever publishes a draft (its writer or the admin) sees the suggested section already selected and confirms it or picks another one, instead of filing the article from scratch. In the simulation the publisher is `newsroom-simulator`; in the demo it is the admin.
- *The admin, in the demo.* Lists drafts and published articles, opens a draft with its suggestion or asks the model for one right away (`POST /articles/{id}/suggest`), publishes it with a section from a drop-down, and corrects the section of published articles: on the demo site `newsroom-web` (tabs *In draft* and *Published*), or in the Swagger UI of `article-service`.
- *Inside the system: monitoring and training.* Every prediction is logged by `classifier-service`; every publication is a row version in the application database, captured by CDC. Monitoring compares the two; training uses the chosen sections as labels.

**How often.** Once per draft text: after a draft is created or edited, `suggestion-worker` classifies it within seconds (it polls every 5 s), so each published article has a suggestion for exactly the text it was published with; the admin's on-demand request adds a few calls in the demo. Assumption: ~250 articles/day, the rate at which the simulator replays the Guardian corpus (the Guardian publishes ~190 articles/day, measured for 2026-10-23); peaks of ~30/hour.

**Goal: less routine at publication.** Without the system the publisher scrolls a list of sections for every article. With it, most articles need one click. Assumption: filing by hand takes ~1 min per article, so at ~250 articles/day the system saves about 4 hours a day, minus ~30 s per corrected suggestion; to be revised with timings measured in Lab 4.

**The online path.**
1. **A draft is created** (`POST /articles`) by its writer, or by the admin on behalf of a writer: the simulator sends the Guardian id, the text and the author (`id`, `name`); an author `article-service` does not know yet becomes a new writer. Status `draft`, no suggestion yet; saving never waits for the model.
2. **The draft gets its suggestion.** `suggestion-worker` picks up drafts without a suggestion, calls `POST /v1/classify` with headline, standfirst, body and author (1 s timeout), and stores the suggestion and the model version in the article row, but only if the draft has not been edited in the meantime. The admin can ask for one draft at once with `POST /articles/{id}/suggest`, which calls the model synchronously and returns the suggestion. An edit (`PUT /articles/{id}`) clears the suggestion, so the worker classifies the new text: the suggestion always belongs to the current text.
3. **The draft is published** (`POST /articles/{id}/publish` with `final_section`) by its writer or the admin:
   - *with the suggested section*: the suggestion is **accepted**;
   - *with another section*: the suggestion is **changed**. Both are labels.

   Assumption: there is no review step, rejection or unpublishing (simplified 2026-11-28, 7.1).
4. **The article is published.** Afterwards its writer or the admin may still edit it (`PATCH /articles/{id}`): headline, standfirst, body and, **during the first 24 h after publication**, the section (F4). The edit updates the same row in place (`lock_version` + 1), as every change in `newsroom` does; the WAL records it as an UPDATE, and the lakehouse keeps it as a new version of the article in `clean.articles`. A section change within 24 h is a **correction**: the label becomes final only at `published_at + 24 h` (`final_at`), so training uses the corrected section (5.2); after that the section is locked and only the text can change.

The state machine has two states and five actions; any other pair returns HTTP 409:

```mermaid
stateDiagram-v2
  [*] --> draft: create (writer for self, admin for anyone)
  draft --> draft: edit (author or admin), suggestion cleared
  draft --> draft: suggest (suggestion-worker, or admin on demand)
  draft --> published: publish with section (author or admin)
  published --> published: edit_published (author or admin)
```

**What happens when a prediction is wrong.** The publisher picks the right section (~30 s). The danger is the publisher *not* noticing: the article lands on the wrong section front, and the wrong section becomes a label. People tend to accept a suggestion they are shown (automation bias), so labels drift towards the model and the acceptance rate looks better than the model is. The design answers this with a holdout (5.4, 5.5): for 10% of articles the suggestion is computed and logged but not shown.

**User stories.**

| # | As a… | I want… | So that… | Where in the design |
|---|---|---|---|---|
| U1 | Publisher (writer or admin) | every draft to show a suggested section | I file most articles in one click | F3, `POST /v1/classify`, p95 ≤ 300 ms |
| U2 | Publisher | to publish with another section when the suggestion is wrong | the article lands on the right front; my choice is the label the system learns from | 5.2, F4 |
| U3 | Writer | to save and publish drafts when the model is down | publishing is never blocked by the classifier | 4, availability and fallback |
| U4 | Writer or admin | to edit a published article later: its text at any time, its section during the first 24 h | the article stays right as the story develops; a section corrected within 24 h becomes the label the model learns | 5.2, F4 |
| U5 | Admin (demo) | to list drafts and published articles, ask the model for the section of a chosen draft, see the suggestion and publish it with a section from a drop-down | the whole loop can be shown by hand | F1, 6.8 |
| U6 | On-call ML engineer | an alert when suggestions start going wrong | I react the same day | 6.6 |
| U7 | Model owner | an honest quality number that publishers' trust in the model does not inflate | promotion decisions are based on real quality | 5.4, holdout |
| U8 | Model owner | to compare a retrained model with the current one on the same recent holdout articles, and promote it by hand | a new model replaces the old one only when it is really better | 5.4, 5.5 |
| U9 | Analyst | to see any article as it was at any moment: text, status, suggestion, section | errors and publishing behaviour can be analysed after the fact | 5.2, `clean.articles` |

**Example: one article through the system.**

| When (UTC) | What happens | What the system stores |
|---|---|---|
| 10:02 | The simulator creates the draft `environment/2026/oct/02/heatwave-closes-schools` "Heatwave closes hundreds of schools" for the Guardian author `profile/jane-doe`, whom Newsroom has not seen before. | A new `users` row `profile/jane-doe` (writer). `articles` row with that id, `draft`, no suggestion. The WAL records two INSERTs. |
| 10:02:04 | `suggestion-worker` picks the draft up; `classifier-service` returns `environment` 0.71, `politics` 0.18, model version 7. | The row: `suggested_section = environment`, `suggestion_shown = true`, `suggested_at`. A row in `inference.prediction_log`. The WAL records an UPDATE. |
| 11:47 | The simulator publishes with `society` (the mapped Guardian section). | The row: `published`, `section_id = society`, `published_by = admin`, `published_at`. The WAL records an UPDATE. The label is provisional until `final_at` = 11:47 next day. |
| 12:05 | The hourly CDC runs for 10:00–11:00 and 11:00–12:00 have read the slot. | Three versions of the article in `clean.articles`; one decision `changed` (`environment` → `society`) in `clean.decisions`; the article is not a training example before `final_at`. |
| Next day, 09:00 | The Guardian moved the article to `politics`; the admin corrects the section on `newsroom-web`, 21 h after publication, so it is still allowed (`replay-edits` later, F11). | A fourth version and a `correction` in `clean.decisions`; the correction is also counted in monitoring. |
| Next day, 11:47 | `final_at`: the section is locked; a later section change is refused with 409. | The label is final: `politics`, from the last version before `final_at`. Every training run after this moment has the article as one example: its text and `politics`. |

**Why a system and not a notebook.** News changes continuously: new events bring new vocabulary and the section mix shifts with the news cycle. During dataset selection, a TF-IDF + logistic regression baseline trained on 2014–2015 HuffPost headlines fell from macro-F1 0.617 (2016) to 0.465 (first half of 2018) with no code change. Here the model also changes its own labels through the publishers. The value is in the loop around the model: capturing every decision, versioning the training data, measuring quality on a holdout the model cannot influence, and retraining by trigger.

---

## 3 Success metrics

Three layers, kept apart. A model can improve while the business metric does not, and the reverse.

| Layer | Metric | Target | Role | How it is measured |
|---|---|---|---|---|
| Business | **Suggestion acceptance rate**: share of published articles with a shown suggestion where the publisher kept the suggested section | ≥ 85% (Assumption, revised after the first simulated week) | Decision metric | `monitor_daily`, from the view `clean.decisions` into `monitoring_metrics`; online as a Prometheus counter in `article-service` |
| Business | **Top-3 coverage**: the chosen section is among the 3 highest-scored classes | ≥ 95% (Assumption) | Secondary | `prediction_log` scores joined with decisions |
| Model | **Macro-F1 on the holdout** (articles whose suggestion was not shown) | ≥ 0.80 and ≥ keyword baseline + 0.10 (Assumption) | **Optimizing** | Offline on the test window (5.4); online over 7-day windows of holdout decisions |
| Model | Per-class recall on the holdout | ≥ 0.60 for every class | **Satisficing** | Same evaluation |
| Model | Acceptance gap: acceptance rate minus holdout accuracy | ≤ 5 points (Assumption) | **Satisficing** | Signals automation bias: publishers accept more than the model deserves |
| System | p95 latency of `POST /v1/classify` | ≤ 300 ms | **Satisficing** | Prometheus histogram |
| System | Share of drafts without a suggestion at publication | < 1% per hour | **Satisficing** | `article-service` counter |
| System | Lakehouse freshness: now − newest `committed_at` in `clean.articles` (commit time: event times of a replay are older by design) | ≤ 2 h | **Satisficing** | measured by `quality_check` of `newsroom_cdc_hourly`, alert in Grafana (6.6) |
| System | Product availability (`article-service`) | ≥ 99% during the demo window (Assumption: single replica) | **Satisficing** | Prometheus `up` and probe results |

Macro-F1 is the optimizing metric because classes are imbalanced (sport and world dominate) and every section matters to its readers. It is computed on the holdout only, because elsewhere the label was influenced by the suggestion (5.4). The acceptance rate is the measure of routine taken off the publisher: every accepted suggestion is an article filed in one click.

---

## 4 Requirements and constraints

### Functional requirements

| # | Requirement |
|---|---|
| F1 | **Articles and roles.** Two roles. A *writer* creates, edits and publishes own articles; the *admin* does the same for any article, creates drafts on behalf of a writer (creating the writer the first time an author appears) and can ask the model for the section of any draft. Both edit published articles (text and section); any logged-in user reads published articles. Status is a state machine `draft → published` (§2); invalid transitions return HTTP 409. Roles and ownership are checked on every request (RBAC). |
| F2 | **Current state only in OLTP.** The database `newsroom` holds the current row of every article, user and section, written with plain CRUD. There are no history, revision, event or outbox tables and no triggers. |
| F3 | **Suggestion for every draft, in the background.** `suggestion-worker` (a second command of the `article-service` binary, its own container) polls every 5 s for drafts with no suggestion, at most 20 per round, calls `POST /v1/classify` with a 1 s timeout and stores `suggested_section`, `suggestion_model_version`, `suggestion_shown` and `suggested_at` (the time of the request; for a replayed draft, `replayed = true`, its `created_at`, F11), guarded by `lock_version` so a suggestion for an outdated text is discarded. A draft edit clears the suggestion. If the classifier fails, the draft stays without a suggestion and the next round retries it; publishing never waits. The admin can request a suggestion for one draft synchronously (`POST /articles/{id}/suggest`). |
| F4 | **The label is the section a person chose, final 24 h after publication** (decided 2026-11-30). Publishing stores `section_id`, `published_by`, `published_at`. During the first 24 h the writer or the admin may correct the section; at `final_at = published_at + 24 h` it is locked (`PATCH` with a new section answers 409; the text can still change). The label of an article is its section at `final_at`, one per article (5.2). |
| F5 | **Holdout.** For 10% of articles (by hash of the article id) the suggestion is computed and logged but not shown (`suggestion_shown = false`). Implemented in Lab 4; until then every suggestion is shown, and Lab 2 evaluates on the Guardian corpus, whose labels the model never influenced. |
| F6 | **Change data capture.** Every committed change of `articles`, `users` and `sections` is captured from the PostgreSQL WAL through the logical replication slot `lake_cdc`. The Airflow DAG `newsroom_cdc_hourly` (`extract → validate → transform → load → build_features → quality_check`) writes the changes of each hour to the raw layer once and then advances the slot, validates them, loads `clean.articles` (one row per committed version, all columns including the text, in commit order) and, once a day, builds `features.author_stats` (F8). Everything after raw can be rebuilt from raw. |
| F7 | **Prediction log.** `classifier-service` writes every request to `inference.prediction_log` (article id, input hash, scores, top section, model version, latency, time, and the author features it was served with: the feature service name and the values read from the online store); the CDC DAG copies the interval's rows to `raw/inference`. |
| F8 | **Features.** The task `build_features` of `newsroom_cdc_hourly`, in every hour that brings new labels and in the run of the day's last hour, computes per-author features from `clean.articles` with event timestamps and a `feature_version` column into `features.author_stats`, the Feast offline store; `materialize` copies the latest values to the online store. |
| F9 | **Training and registry.** `train_classifier` trains the keyword baseline and the model on a time-based split, logs parameters, metrics, data version and commit to MLflow, and registers the model with aliases. |
| F10 | **Guardian corpus.** The DAG `guardian_corpus_daily` (daily at 01:00 UTC, no catchup) has `newsroom-simulator` download, as the button *Update Guardian data* does and with the key only the simulator holds, the articles whose last modification fell on UTC day D (new articles and edits of older ones) and stores the responses unchanged in `data/external/guardian/date=D/`, an external source outside the lakehouse, versioned with DVC; `_corpus.json` at its root records the period. This corpus is the input of the simulator and the reference set of the parity check of the training examples (5.4); training itself reads the newsroom, never these files. |
| F11 | **Simulator.** `newsroom-simulator` (`make simulate`) works only through the public API, logged in as the admin, in two commands over chosen corpus days: `load` creates a draft for each article in time order, with the Guardian id as the article id and the first contributor tag as the author (`staff` if none); `publish` takes no days: it publishes every current draft with the mapped Guardian section, whatever the suggestion (the simulated publisher never makes a mistake). **Replay keeps the Guardian time** (decided 2026-11-30): newsroom must look like the Guardian API, so every replayed event carries Guardian's time, not the time of the replay. `load` sends `created_at` = `firstPublicationDate` − 1 h (Assumption: the API gives no draft time; one hour of editing), the suggestion gets the same time, and `publish` sends `published_at` = `firstPublicationDate`; only the admin may send times, never in the future, and `published_at` ≥ `created_at`; such rows have `replayed = true`. The DAG `guardian_corpus_daily` replays each new corpus day right after downloading it (`replay_day`), so the history reaches yesterday and the live actions on `newsroom-web` continue the same timeline. Drafts not in the corpus (made by hand) have no label and stay drafts. Only articles first published from 2026-07-01 on, in a mapped section, are loaded. Both commands can be rerun: an existing id is not created twice, a published article is left alone. `publish` is also the **Publish all** button of `newsroom-web`: the endpoint `POST /simulator/publish-all`, which `newsroom-simulator` serves behind nginx, checks the token of the admin who pressed it with `article-service` and runs `publish` with it as a background job (202; the page follows `GET /simulator/jobs/current`). The answer key stays in the simulator: `article-service` never receives it. **Assumption:** edits are not replayed yet. A corpus partition holds only the latest version of each article (measured 2026-11-28: each of 33 865 ids appears once), so a `replay-edits` command needs a second download of the same days later; until then, edits of published articles are made by hand in the demo. |
| F12 | **Monitoring.** Log inputs, predictions and decisions; compute acceptance, holdout quality and drift; raise an alert when a threshold is crossed; trigger retraining. |

### Non-functional requirements

| Category | Requirement |
|---|---|
| **Freshness** | The label exists at `published_at`, in the application database. The lakehouse sees it within 2 h (hourly CDC runs plus run time). Features are recomputed daily; Feast TTL = 48 h (two daily rows: the DuckDB offline store of Feast 0.66 accepts only whole days), so an older value means two daily feature runs failed and is treated as missing. |
| **Latency and throughput** | `POST /v1/classify` p95 ≤ 300 ms, p99 ≤ 800 ms. Product API p95 ≤ 200 ms. Sustained 1 request/s, bursts of 5 requests/s. One CDC run ≤ 5 min. |
| **Availability and fallback** | Publishing never depends on the model: a failed or slow classification leaves the article without a suggestion (F3). `classifier-service` loads `@champion` at startup and reports ready only after the model is loaded; if prediction fails for a request, it answers with the keyword baseline (lexicon shipped in the image) and `fallback_used = true`. An unknown author or an unreachable online store gives default feature values (global class prior). If the CDC DAG is down, the product is unaffected: changes wait in the slot, capped by `max_slot_wal_keep_size` (6.6). If the Guardian API is down, the simulator replays the corpus already downloaded. |
| **Reproducibility** | Any registered model can be rebuilt from its MLflow run: tags `git_commit` (+ `git_dirty`), `data_version` (DVC hash of the training snapshot, its `.dvc` file an artifact), `as_of`, `split`, `section_map_version`, `keyword_lexicon_version`, `feature_service`, `feature_version` (`news.training.tracking`); the model is the pyfunc `SectionClassifierModel`, which computes `article_features()` itself. `make setup` recreates the environment from `uv.lock`; `dvc pull` restores the corpus and the training snapshots without a Guardian key; clean and features can be rebuilt from raw. `make reproduce RUN_ID=… | MODEL=news-section-classifier@champion` (`news.training.reproduce`) walks this chain backwards without the lakehouse: the commit must exist (another HEAD is a warning), the `.dvc` artifact must name `data_version`, `dvc pull` and an md5 check restore the snapshot, the same training runs with the same windows and seed, and validation and test macro-F1 must be within ±0.01 of the run (exit 1 otherwise); the reproduction is logged with `reproduces=<run_id>` and never registered. Measured 2026-12-01 from a clean clone: `@champion` (version 4) rebuilt with difference 0.0000. |
| **Adaptability** | New labels arrive with every publication. New models enter through weekly retraining, a run triggered by the quality alert, or a manual run, always as `@challenger`; they replace `@champion` only through the promotion gate (5.4) and a human approval (5.5). New sections enter through the versioned section map and the `sections` table. |
| **Observability without ground truth** | Before a decision exists: predicted-class mix, confidence, input drift, share of articles without a suggestion. After decisions: acceptance rate (shown suggestions), macro-F1 (holdout), override matrix, corrections. |
| **Cost and resource ceilings** | Local stack fits in 8 GB RAM and 4 CPU cores (Minikube 4 GB + host services). Training on CPU only, ≤ 30 min per run. Guardian API usage ≤ 400 calls/day (20% headroom under the 500/day limit): the corpus DAG uses ≤ 3 calls/day and the weekly takedown check ~35; the backfill is paced under the cap. WAL kept for the slot ≤ 1 GB. Monthly cloud cost: $0 for the course (local); managed cloud estimate in 6.7. |

### In scope

- Newsroom: `article-service` (API), `classifier-service`, `newsroom-simulator`; the demo runs as the admin on `newsroom-web` (one static page over the same API: tabs *In draft* and *Published*, the model's suggestion, a section drop-down to publish or correct), or in the Swagger UI of `article-service`.
- English Guardian articles of `type=article` as the corpus, with full body text.
- Single-label classification into 9 topical project sections (5.1).
- CDC from PostgreSQL into a Delta lakehouse (raw, clean, features); features, training, registry, serving, monitoring and the retraining loop.
- Local deployment on the reference stack; cloud equivalents named, not deployed.

### Out of scope

- Real user accounts: self-registration, password reset, OAuth. Users are rows of `users`: one admin and the writers created with their first article; `POST /auth/login` checks a bcrypt password hash and issues a JWT with the role (6.4).
- Live blogs, galleries, video, audio, interactives, crosswords (non-`article` Guardian types); the Opinion pillar (`commentisfree`); the regional news desks (`world`, `us-news`, `uk-news`, `australia-news`, `news`), whose section is a place rather than a topic (5.1).
- An editorial review step, readers as a role, rejection and unpublishing (7.1).
- Images in articles beyond storing a key in `article_assets`.
- A message broker and stream processing (Kafka, Debezium, Spark, Flink): CDC is read in batch by Airflow (7.1).
- Any commercial use or redistribution of Guardian content.

---

## 5 Methodology

### 5.1 Problem statement

**Framing: single-label text classification.** Input: the current text of a draft (headline, standfirst, body, author id, time of the request). Output: a probability for each of 9 project sections and the top section, which becomes the suggestion.

- *Why single-label.* The publisher files the article under one section, which decides the front it appears on; that one choice is the label.
- *Why a suggestion and not an automatic decision.* The publisher always confirms. The model saves the click, it does not publish.

**Classes.** Nine topical classes, mapped from Guardian `sectionId` values by `configs/section_map.yaml` (versioned in Git). The same nine classes are the rows of the `sections` table that publishers choose from. There is no catch-all `other`: a class says what the article is about.

| Class | Guardian `sectionId` values | Articles first published 2026-07-01 → 2026-09-30 |
|---|---|---|
| `sport` | `football`, `sport` | 2 649 |
| `arts` | `music`, `stage`, `books`, `artanddesign`, `culture` | 1 529 |
| `lifestyle` | `lifeandstyle`, `food`, `travel`, `fashion`, `wellness`, `thefilter`, `thefilter-us` | 1 191 |
| `screen` | `film`, `tv-and-radio`, `games` | 1 126 |
| `business` | `business`, `money`, `media` | 941 |
| `society` | `society`, `education`, `global-development`, `inequality` | 673 |
| `politics` | `politics`, `law` | 633 |
| `environment` | `environment` | 626 |
| `science-tech` | `technology`, `science` | 476 |
| excluded | `commentisfree` (opinion); `world`, `us-news`, `uk-news`, `australia-news`, `news` (regional desks) | 5 866 |
| unmapped | about 50 sponsored and service sections, 1–14 articles each; left out and counted (6.9) | 114 (0.7%) |

Counted on the corpus of 2026-11-28: articles first published 2026-07-01 → 2026-09-30, 15 824 in total, 70 distinct `sectionId` values. The regional desks (31% of the window) say where a story happened, not what it is about; their topic would need keyword tags, which the corpus does not request, so they are left out of training and replay rather than forced into a class. The smallest class is 476 articles, the largest 2 649 (5.6×).

**Rejected framings.**
- *The 5 `pillarName` values* (News, Opinion, Sport, Arts, Lifestyle): too coarse to be useful to a publisher.
- *Fully automatic filing without a publisher.* No label would ever be produced, and wrong sections would go straight to readers.

### 5.2 Data

**Two sources, kept apart.**

| | A. Newsroom (the product) | B. Guardian corpus (the synthetic world) |
|---|---|---|
| What it is | Articles, users and publishing decisions in PostgreSQL database `newsroom`, current state only; every committed change captured by CDC | Real Guardian articles with text, author, publication time and the Guardian's section |
| Who writes it | `article-service` only | DAG `guardian_corpus_daily` |
| Who reads it | CDC (`newsroom_cdc_hourly`) into the lakehouse; never queried by analytics or training directly | `newsroom-simulator` (replay), `make entity-df SOURCE=parity` (reference set of model v1's examples, 5.4) |
| Labels | The section at `final_at` = first publication + 24 h, corrections included (F4, 5.2) | The mapped Guardian `sectionId`: an **answer key** for the simulator's publishing (so a replayed article's newsroom label equals it), never a model input in production |
| Batch grain | One hour of commits (`commit_ts` in the data interval) | One UTC day of last modifications |

**Guardian corpus request.** One request per UTC day D, the articles whose last modification fell on that day (decided 2026-11-27 from a measurement of 4 calls):
```
/search?from-date=D&to-date=D&use-date=last-modified&type=article
       &order-by=oldest&page-size=200&page=N
       &show-fields=headline,standfirst,bodyText,firstPublicationDate,lastModified,productionOffice,lang
       &show-tags=contributor
header api-key: $GUARDIAN_API_KEY
```
The key travels in the `api-key` header, so it never appears in a URL or a log line. Only finished days are downloaded (D before today, UTC: measured, every `lastModified` of a partition lies inside D in UTC). Each response page is stored unchanged as `data/external/guardian/date=D/page-N.json`, plus `_manifest.json` (the query without the key, `fetched_at`, `total`, articles per page, the sha256 of each page, and how many articles were first published on D). A partition is written once, atomically (temporary folder, then rename), and only when all its pages are fetched; a rerun finds it and makes no calls; if `total` changes between pages (an article was edited meanwhile), the day is not written and the next run retries it. The downloader is `newsroom-simulator corpus` (Go, `make corpus`; the manifest format is the one the first, Python writer used, reproduced byte for byte on all 150 partitions). Without a start day it asks for every missing day from the first corpus day to yesterday, so a gap or a new day costs calls and a present day costs none. After a run that added data it rewrites `_corpus.json` at the corpus root: first and last day, number of days, missing days inside the period, number of articles, and the last run (days written, calls used). The file lies inside the DVC-tracked folder, so every data version carries its own period; the partitions stay the truth and the file is recomputed from them. The same update runs from the admin page (*Update Guardian data*, a job of `newsroom-simulator`), which then runs `dvc add` and `dvc push`, so the remote always has the days the page shows; the newsroom database is not touched.

**What a partition holds, measured.** The API returns only the current version of an article, so an article lies in the partition of its **last** edit: the same day 2026-10-23 returned 271 articles on 2026-10-25 and 128 on 2026-11-27, because the others were edited again later. Two consequences:
- *Backfill* (days downloaded long after the fact) has each article once, in its final version: the corpus is complete, but earlier versions are lost. Measured on 2026-07-01 → 2026-11-26: 33 865 articles, each id in exactly one partition.
- *Daily download* (day D fetched on D+1) catches an edited article again in a later partition, so pairs of versions exist only from the day `guardian_corpus_daily` starts to run daily. Measured for 2026-11-26 fetched on 2026-11-27: 211 articles, 121 published that day and 90 earlier. Assumption: how many of those edits change the text or the section is measured on 2026-11-28 (5 calls) and recorded here.

**Corpus window and size.** Cold-start window 2026-07-01 → 2026-09-30 (since 2026-11-30 not a separate data set: the first training run, 5.4, takes the newsroom labels of these days; the corpus set stays as the reference of the parity check): the cold-start set is every article with `firstPublicationDate` in the window, taken from all partitions (an article published in September and edited in October lies in October's partition), with its final section; once daily downloads put an id in several partitions, training keeps the version with the latest `lastModified`; `webPublicationDate` is used when `firstPublicationDate` is missing (8% of articles). Replay window from 2026-10-01 onwards. Measured: the backfill 2026-07-01 → 2026-11-26 is 149 days, 250 calls, 33 865 articles, 221.7 MB; 15 824 articles fall in the cold-start window (measured again on 2026-11-30 with the corpus to 2026-11-29: 15 826, of which 9 846 map to the 9 classes, 5 866 are in excluded sections and 114 in unmapped ones; the 9 846 are the cold-start `entity_df`; after the replay with Guardian times, the newsroom `entity_df` for the same window equals it article by article: same `text_hash`, label, author and `event_timestamp`, checked by `make entity-df SOURCE=parity` and an integration test), 9 706 after it, and 8 335 (25%) were first published before 2026-07-01 and are skipped. The corpus is slightly above 200 MB and is not sampled (decided 2026-11-28): the pages stay exactly as received, and the README states the size.

**Users and ids from the corpus.** Guardian ids are used directly as keys, with no surrogate id and no `external_ref` (decided 2026-11-28). An article's id is its Guardian id (`science/2026/nov/20/…`); an article created by hand in the demo gets `newsroom/YYYY/mon/DD/<slug>`. A writer's id is the Guardian contributor tag (`profile/donna-lu`) and the name its `webTitle`; an article with several contributors is written by its first one, and one without a contributor by the writer `staff`. Writers are not seeded: `article-service` creates one the first time the admin creates a draft for an unknown author. Measured on the corpus of 2026-11-28: 2 609 distinct first contributors (1 077 with one article), 15.1% of articles without a contributor, 6.4% with several. Only the tag id and the name are copied; bios, e-mails and social handles are not. The seed job creates only `admin` and `staff`.

**Application schema (database `newsroom`).**

| Table | Columns | Notes |
|---|---|---|
| `users` | `id` (text), `name`, `role` (`writer`, `admin`), `password_hash`, `created_at` | `id` = Guardian contributor tag, `staff` or `admin`. `password_hash` is bcrypt with its own salt per row; all writers share one password (`WRITER_PASSWORD`), the admin has its own (`ADMIN_PASSWORD`) (6.4) |
| `sections` | `id`, `name`, `active` | The 9 classes of 5.1 |
| `articles` | `id` (text), `author_id`, `status` (`draft`, `published`), `headline`, `standfirst`, `body`, `suggested_section`, `suggestion_model_version`, `suggestion_shown`, `suggested_at`, `section_id`, `published_by`, `published_at`, `lock_version`, `created_at`, `updated_at`, `replayed` (the row was replayed from the Guardian corpus with Guardian times, F11) | One row per article, current state; `created_at`, `suggested_at`, `published_at` and `updated_at` are event times (5.2 "Two clocks"). `id` = Guardian id; it starts with the Guardian section, so it is never a model input (5.4) |
| `article_assets` | `id`, `article_id`, `s3_key`, `content_type` | Images live in the MinIO bucket `media` |

The text is a `text` column (5–30 KB per article; PostgreSQL compresses long values and stores them out of line, TOAST), so one transaction covers text and status. The prediction log is in a separate database, `inference`, owned by `classifier-service` (6.2): it is the service's request log, not part of the article.

**Change data capture.** PostgreSQL writes every change to its write-ahead log (WAL) before commit. Logical replication decodes the WAL into row changes:
- configuration: `wal_level = logical`, `max_slot_wal_keep_size = 1GB`;
- one-time migration (goose, `services/article-service/migrations/00001_newsroom_schema.sql`): `ALTER TABLE articles REPLICA IDENTITY FULL` (every event carries the whole row, including the long `body`; without it an UPDATE of another column leaves unchanged TOAST values out of the event), `CREATE PUBLICATION newsroom_cdc FOR TABLE articles, users (id, name, role, created_at), sections` (`password_hash` never enters the stream);
- created by the CDC pipeline, not by the migration (`news.cdc.ReplicationSlot`): the role `lake_cdc` (`REPLICATION`, `SELECT` only on `newsroom`) and the slot `lake_cdc` with the `pgoutput` plugin on the publication `newsroom_cdc`;
- the slot keeps every change until it is advanced, so nothing is lost while the DAG is down.

**Two clocks: event time and commit time** (decided 2026-11-30). *Event time* is when something happened in the world of Newsroom: the `created_at`, `suggested_at`, `published_at` and `updated_at` of the row, which are Guardian's times for replayed articles (F11) and the real time for live ones. *Commit time* is when the change reached the WAL. The lakehouse orders versions by commit (`commit_lsn`, the only true order), receives them by commit (raw is the log of what arrived in an hour) and places them by event time (clean, features, labels, `entity_df`), the way the corpus places an article by its day (`date=D`). A replay of July in November therefore lands in July. Late data are normal: a replayed day arrives about a day late, a backfill months late; `load` merges by the key of a version and `build_features` recomputes the days the new labels touch.

**The DAG `newsroom_cdc_hourly`** (`CronDataIntervalTimetable("@hourly", timezone="UTC")`, `catchup = True` and `max_active_runs = 1`, so every hour gets its own run, in order; the batch is `[data_interval_start, data_interval_end)`, and every task after `extract` reads only the run's hour):
1. `extract` (`news.cdc.extract.CdcExtractor`): if the run's hour has a manifest in raw, it reads nothing. Otherwise it reads the slot without consuming it (`pg_logical_slot_peek_binary_changes`), decodes the `pgoutput` messages (`Begin`, `Relation`, `Insert`, `Update`, `Delete`, `Commit`; `news.cdc.PgOutputDecoder`) losslessly, keeping every value as the text PostgreSQL sent and taking a TOAST value left out of an update (the unchanged `body`) from the old row, and writes every change committed before `data_interval_end` to raw, one partition per table and commit hour: `raw/newsroom/<table>/hour=YYYY-MM-DDTHH/changes.parquet`, one row per change: `_lsn`, `_end_lsn`, `_commit_ts`, `_xid`, `_op` (`I`, `U`, `D`, `T`), `_unchanged`, then the table's columns as text. Every object is written once, with a conditional PUT (`If-None-Match: *`, refused with 412 when the key exists); the manifest `raw/newsroom/_manifests/hour=YYYY-MM-DDTHH.json` is written last and marks the hour complete, also for an hour without changes (no Parquet file then). Changes of an earlier hour still in the slot (its run failed) go to their own commit hour. Only after every partition of the batch is written is the slot advanced (`pg_replication_slot_advance`): to the end LSN of the last transaction written, or, when nothing is left waiting, to the WAL position read before the peek, because the WAL is shared by every database of the server (Airflow writes to it all the time) and a slot that moved only on `newsroom` changes would hold that WAL back; the decoder is covered by unit tests on recorded `pgoutput` bytes, because raw is the only copy once the slot has moved; changes committed after the interval end stay in the slot for the next run. It also copies the hour's rows of `inference.prediction_log` to `raw/inference/hour=…`.
2. `validate` (`news.cdc.validate.ChangeValidator`): the quality gate on the hour's raw rows (6.6). It checks only what OLTP cannot see, because it is about the pipeline rather than one row: **schema**, the contract between `newsroom` and the pipeline (every expected column present, NOT NULL columns filled, every value parsing as the type `transform` casts it to; a new column is only a warning, since migrations add columns), and **continuity**, no change lost between OLTP and raw (every edit and publication raises `lock_version` by 1 and the suggestion write leaves it unchanged, so per article, in LSN order, an insert starts at 1 and each next change differs by 0 or 1; 5.6 extends this across hours against clean). Status transitions, empty bodies and unknown sections are not checked: `article-service` and the constraints of `newsroom` already enforce them, so such a rule could never fail on real data. More than 5% bad rows fails the task without a retry, and nothing reaches clean. A manual run with conf `demo_prefix`/`demo_hour` (`make cdc-gate-demo`) skips `extract` and validates a deliberately broken batch in `raw/_demo_bad`: the evidence that the gate fails.
3. `transform` (`news.cdc.transform.CleanArticlesJob`): turns the hour's `articles` changes into typed versions (`ArticleVersions`): `version_id` = the change's LSN as a number, `commit_lsn` = the end LSN of its transaction (the order in which versions became visible, which also places the snapshot's version 0 correctly among changes committed around it), `valid_from` = the row's `updated_at` (event time), `committed_at` = `_commit_ts` and `ingested_hour` = the raw hour (or `snapshot`), `event_date` = the UTC day of `valid_from`, `is_deleted` for a `D` (Assumption: a delete happens at its commit time, since the deleted row carries no new `updated_at`; Assumption: two changes of one article in one transaction share `updated_at`, because `now()` is the start of the transaction, and give a zero-length interval, ordered by `version_id`; `article-service` makes one change per transaction, so this does not happen through the API), `replayed` typed as a boolean, times, integers and booleans typed, deduplicated by (`article_id`, `version_id`); a `T` row has no article and is left out. The versions are staged as Parquet in `lake/staging/clean_articles/hour=…/`; the first run also stages the snapshot, whose rows keep their own event times.
4. `load`: merges the staged versions into the Delta table `clean.articles` on MinIO, partitioned by `event_date` (`DeltaTable.merge` on `article_id` and `version_id`, insert when not matched; commits guarded by conditional PUT on the ETag). A version is immutable, so a rerun matches every row and inserts nothing; the merge touches only the partitions of the batch's event days.
5. `build_features` (`news.features`): recomputes, in one DuckDB query and one Delta overwrite (`event_date IN (…)`), the partitions of `features.author_stats` (5.3) that need it: those touched by the labels that arrived with the run's raw hour (`ingested_hour`; a label decided at l for an article first published at p counts in the rows of days max(l, p) + 1 … p + 30), those missing between the first label and the end of the interval (the snapshot, a failed run), and, in the run whose interval ends at 00:00 UTC (23:00–24:00 of day D), `event_date = D+1`. No partition whose `event_timestamp` is after the end of the interval is written: it would miss labels still to come. Each partition is recomputed whole from all labels in `clean.articles`, so a rerun gives the same rows; an hour without new labels writes nothing. The written dates go to `quality_check` through XCom. Assumption: a past row recomputed later holds what the newsroom knew at that time on the event-time axis (a replayed label counts from its Guardian time), not what the lakehouse knew then; this is what point-in-time training on event time needs.
6. `quality_check` (`news.quality`), the result after the input gate of `validate`: the hour's raw `articles` changes equal the clean versions with that `ingested_hour` (and the snapshot's), the slot holds under 256 MB of WAL; for every `author_stats` partition the run wrote, one row for every author with a live article published in the 30 days before `event_timestamp` (read from the current state of `clean.articles`, not from the label rule), one row per author, shares summing to 1. Any failure fails the run without a retry. Freshness (end of the interval − newest `committed_at`) is measured and logged, not enforced: a quiet newsroom has old versions and nothing is wrong, so the > 2 h alert (6.6) is Assumption: raised only while `article-service` reports writes.

**Why it is idempotent.** Raw is written once per hour; clean is a merge on the immutable key of a version; features are whole partitions recomputed from all of clean: a rerun of the interval finds the raw partitions, reads nothing from the slot, inserts no version twice and rewrites the same `author_stats` partitions with the same rows, so the row counts are the same. The slot is advanced right after raw is written, because raw is then the durable copy: a failure in a later task is fixed and the interval rerun from raw, without the slot. If `extract` fails between writing and advancing, the next run keeps the partitions it finds and advances. **Versions without `valid_to`:** `clean.articles` is the history itself: the versions of an article in `commit_lsn` order, each with its `valid_from`; the current state is the last version. No reader needs a stored `valid_to` or `is_current` (label decisions compare a version with the previous one, `LAG`), and storing them would mean updating the previous version, often in an older partition (7.1). DuckDB reads the table registered as an Arrow dataset, so no DuckDB extension is needed. **Initial snapshot:** rows that existed before the slot was created are not in the WAL, so the first run writes a `SELECT` of each table as version 0 (`_op = 'S'`, one REPEATABLE READ transaction, values as text, `_lsn` = the WAL position of the read) to `raw/newsroom/<table>/snapshot/rows.parquet`. A slot that has to be created while raw already has a snapshot means lost WAL: `extract` stops with an error instead of leaving a silent gap (reset with Init). **Schema changes:** DDL is not replicated; migrations go through goose (`article-service`) in this repository, and `extract` reads the table description from the stream's `Relation` messages.

**Lakehouse tables** (bucket `lake`, the three layers of Lab 2: raw, clean, features; Delta Lake on MinIO, `deltalake` without Spark; queried with DuckDB):

| Layer | Table | One row = | Key columns |
|---|---|---|---|
| raw | `raw/newsroom/<table>/hour=…`, `…/snapshot`, `_manifests/` | one change from the WAL, decoded, as received | `_lsn`, `_end_lsn`, `_commit_ts`, `_xid`, `_op`, `_unchanged`, full row as text |
| raw | `raw/inference/hour=…` | one classifier request | copy of `prediction_log` |
| clean | `articles` (Delta, partitioned by `event_date`: the UTC day of the event time) | one committed version of an article | all `articles` columns typed (`id` as `article_id`), `version_id` (LSN), `commit_lsn`, `lsn`, `op`, `valid_from` (event time), `committed_at`, `ingested_hour`, `is_deleted` |
| clean | view `decisions` | one publication or correction | `article_id`, `action` (`accepted`, `changed`, `correction`), `suggested`, `final`, `shown`, `model_version`, `published_at`, `published_by` |
| features | `author_stats` (Delta, partitioned by `event_date`; the Feast offline store) | author × day | `author_id`, `event_timestamp`, `author_articles_30d`, `author_class_share_30d_<class>` ×9, `feature_version` (5.3) |

**Not stored in the lakehouse:** the training examples and the training set. `entity_df` (one example per article whose label is final at the training time `as_of`: `article_id`, `version_id`, `author_id`, `event_timestamp`, text, `text_hash`, `label`, `published_at`, `final_at`, `in_holdout`; `news.features.entity_df`) is a DuckDB query over `clean.articles`, run by `train_classifier`; the corpus set used for the parity check has the same columns (no `version_id`, `event_timestamp` = first publication, the text prepared as `newsroom-simulator` prepares a draft, so one article has one `text_hash` in both); `training_dataset` is what Feast returns for it from `author_stats` (5.3). Each training run exports its `training_dataset` to DVC (Versioning below). A stored table of label decisions was dropped (7.1): it held the result of the same query.

**Partitions** (revised 2026-11-30). Raw is partitioned by the hour it was received (commit time): one run writes one hour, once. Clean and features are partitioned by the day of the event (`event_date`), like the corpus (`date=D`), so a replay of July lands in July and a query of one day reads one folder. A day, not an hour: a replay puts versions of hundreds of days into one commit hour, and hour partitions of event time would be thousands of tiny folders. Clean is written by merge on the version key, features by overwriting whole partitions (`predicate` overwrite, the `replaceWhere` of Delta). Assumption: partitions are kept although Databricks advises against partitioning tables under 1 TB (ours hold kilobytes; liquid clustering is the advice for new tables), because the `event_date=…` folders make the placement by event time visible in MinIO for the review; a weekly `optimize.compact()` keeps the small files few. Revisit if a table grows past a few GB.

**Data model, from OLTP to training and serving:** what each layer holds, which task writes it, and how training and serving read the one feature table.

```mermaid
flowchart LR
  subgraph OLTP["PostgreSQL newsroom"]
    PG[("articles<br/>1 row per article,<br/>UPDATE in place")]
    WAL[["WAL → slot lake_cdc"]]
  end
  subgraph DAG["DAG newsroom_cdc_hourly · run = hour H"]
    E["extract"] --> V{{"validate"}} --> T["transform"] --> L["load"] --> B["build_features<br/>days touched by new labels<br/>+ tomorrow at 23:00"] --> Q{{"quality_check"}}
  end
  subgraph LAKE["bucket lake · Delta"]
    RAW[("raw/newsroom/articles<br/>hour=H of commit · one change")]
    CA[("clean.articles<br/>event_date=D of the event · one version<br/>MERGE on article_id, version_id")]
    AS[("features.author_stats<br/>event_date=D · author × day<br/>full history<br/>= Feast OFFLINE STORE")]
  end
  PG --> WAL --> E
  E --> RAW
  L --> CA
  CA --> B
  B -->|"writes"| AS
  CA -->|"SQL at training time:<br/>label decisions,<br/>latest label per text"| TE[["entity_df · not stored<br/>row = example:<br/>author_id, event_timestamp,<br/>text, label"]]
  subgraph FEAST["Feast · feature view author_stats"]
    PITJ{{"get_historical_features<br/>point-in-time join<br/>entity_df ⋈ author_stats<br/>on author_id and event_timestamp"}}
    ON[("ONLINE STORE<br/>PostgreSQL inference<br/>latest row per author")]
  end
  AS -->|"materialize: offline → online,<br/>latest row per author · Lab 4"| ON
  TE -->|"left table:<br/>examples"| PITJ
  AS -->|"right table:<br/>author features"| PITJ
  PITJ --> TD[["training_dataset · not stored in lake<br/>example + author features<br/>= X and y; snapshot in DVC"]]
  TD --> TRAIN["train_classifier<br/>MLflow run"]
  REQ["request /v1/classify<br/>text + author_id"] --> CS["classifier-service"]
  ON --> CS
  CS -->|"every request + served<br/>author features"| PL[("prediction_log<br/>→ raw/inference")]
```

```mermaid
erDiagram
  RAW_ARTICLES ||--o| CLEAN_ARTICLES : "_lsn = version_id"
  CLEAN_ARTICLES ||--o| ENTITY_DF : "label decision, latest label per text"
  CLEAN_ARTICLES }o--o{ AUTHOR_STATS : "author labels in the 30 days before event_timestamp"
  ENTITY_DF }o--o| AUTHOR_STATS : "PIT: author_id, latest event_timestamp not after the example"
  ENTITY_DF ||--|| TRAINING_DATASET : "plus author features"
  RAW_ARTICLES {
    string _lsn "WAL position of the change"
    string _end_lsn "end of the transaction"
    timestamp _commit_ts
    string _op "I U D T"
    string id
    string status "every column as text"
    string hour "partition"
  }
  CLEAN_ARTICLES {
    string article_id PK
    int64 version_id PK "LSN as a number"
    int64 commit_lsn "version order"
    string op "I U D S"
    timestamp valid_from "event time: updated_at of the row"
    timestamp committed_at "commit time"
    string ingested_hour "raw hour or snapshot"
    bool is_deleted
    string author_id
    string status
    string headline
    string standfirst
    string body
    string section_id
    string suggested_section
    bool suggestion_shown
    timestamp suggested_at
    timestamp published_at
    int64 lock_version
    bool replayed
    date event_date "partition: day of valid_from"
  }
  ENTITY_DF {
    string article_id
    int64 version_id "source version"
    string author_id "PIT key"
    timestamp event_timestamp "moment of the example"
    string headline
    string standfirst
    string body
    string label "one of 9 classes"
    timestamp published_at "for the split"
    timestamp final_at "published_at + 24 h: label final"
    bool in_holdout
  }
  AUTHOR_STATS {
    string author_id PK
    timestamp event_timestamp PK "00:00 UTC of day D+1"
    int64 author_articles_30d
    float author_class_share_30d_x9 "9 columns, one per class"
    string feature_version
    date event_date "partition"
  }
  TRAINING_DATASET {
    string article_id
    timestamp event_timestamp
    string headline "and the other entity_df columns"
    string label "y"
    int64 author_articles_30d "from author_stats"
    float author_class_share_30d_x9 "from author_stats"
  }
```

The acceptance rate per day, section and model version and the override matrix (suggested → chosen) are computed from `clean.decisions` by `monitor_daily` into `monitoring_metrics` (6.6); they are monitoring numbers, not lakehouse tables.

**Labels and their delay.**
- **One label per article, final 24 h after publication** (F4, decided 2026-11-30; it replaces the earlier rule of one label per publication and per later correction). `final_at = published_at + 24 h`; the label is the `section_id` of the last version of the article (in `commit_lsn` order) with `valid_from < final_at`, and the example's text is the text of that same version, so text and label always belong together. Corrections within 24 h are therefore already in the label; later section changes cannot happen. An article deleted before `final_at` has no label.
- A training run at `as_of` takes every article with `final_at ≤ as_of`: "every article that has lived at least one day". There is no separate cold-start set: the first run is the same rule (5.4).
- `event_timestamp` of an example is the moment the model was asked: `suggested_at` (the moment serving sees), or `published_at` when the article got no suggestion; both are event times, so a replayed article is an example at Guardian's time. Assumption: when the text was rewritten within the 24 h, the example has the rewritten text but the time of the first suggestion. The label delay is 24 h plus up to 2 h until the lakehouse sees the version. Corrections are also counted in monitoring (6.6).
- The rule lives in one module, `news.features.labels`, used by `train_classifier` (`entity_df`) and by `build_features` (author statistics).
- **Inputs and label come from the same version.** Every draft edit clears the suggestion and the worker writes a new one only for an unchanged `lock_version`, so the version at first publication holds the text, the suggestion of exactly that text, and the chosen section. A draft published before the worker reached it (or while the classifier was down) has no suggestion and counts in "drafts without a suggestion", not in the acceptance rate; the simulator therefore publishes only drafts that already have a suggestion (`publish --all` skips the others and reports them).
- **Holdout labels are independent of the model**; shown-suggestion labels are not (5.4).

**Available at serving time vs training time.**

| Data | Training | Serving (when the draft is classified) |
|---|---|---|
| `headline`, `standfirst`, `body` | ✅ version of the label decision (at first publication, the text the suggestion was computed for) | ✅ in the request |
| `author_id`, `suggested_at` | ✅ | ✅ in the request |
| Author history features | ✅ point-in-time from the Feast offline store | ✅ latest value from the online store |
| `section_id` (chosen at publication or correction) | ✅ as **target only** | ❌ (that is what we predict) |
| `suggested_section`, `suggestion_model_version` | ❌ as inputs (they would teach the model to copy itself); ✅ for monitoring | ❌ |
| Guardian `sectionId`, keyword tags, `webUrl`, and the article `id` (it starts with the Guardian section) | ❌ as inputs; the Guardian section reaches training only as the newsroom label the simulator published | `id` is sent only as a log key; the model never reads it (5.4) |

**Versioning.** DVC tracks the Guardian corpus (`data/external/guardian`; it is a source, not a lakehouse layer: raw holds only what Newsroom and `classifier-service` produce) and each `training_dataset` a training run reads (exported to `data/training/`), pushed to the MinIO bucket `dvc`. The DVC hash is the data version; `train_classifier` stores it on the MLflow run as `data_version` and logs the `.dvc` file as an artifact. One file per `as_of`, `data/training/as_of=<YYYY-MM-DDTHH>.parquet` (`news.training.snapshot`), written without index and library metadata, so the same rows give the same bytes and an export repeated for one `as_of` keeps its hash; loading a snapshot pulls it by its `.dvc` pointer and checks the md5 before training. Model v1's snapshot: 9 722 rows, 23.3 MB, md5 `74bd89661bab2c1a278875b3b67726cc` (2026-12-01); training from it gives the same test macro-F1 as training from the lakehouse (0.793). Clean and features are not versioned separately: they can be rebuilt from raw.

**Dataset checklist (Lab 1, step 1).**

| Item | Justification |
|---|---|
| Time axis | Every publication has `published_at` and every change a `commit_ts`; the corpus has publication times and the API filters by date, so new data keeps arriving. |
| History to hold out a period | Newsroom labels from 2026-07-01 (replayed with Guardian times), split by days of `published_at` (5.4); publications accumulate daily from the replay. |
| Labels with known delay | The section at `final_at` = publication + 24 h (corrections within 24 h included); delay = 24 h plus ≤ 2 h until the lakehouse. Holdout labels are unbiased. |
| Text surface or corpus | Full article body text. The same corpus is the document base for the Lab 3 retrieval component. |

### 5.3 Techniques

**Baseline first: rule-based keyword classifier.** For each class, a lexicon of 20–40 words and phrases is written by hand from the section names and common news vocabulary, without looking at the data (decided 2026-12-01, instead of mining the training window: nothing to fit, so nothing leaks). An article gets the class with the most whole-word keyword matches in the model's text input (headline + standfirst + body[:300], the `text` of `article_features()`), or the most frequent class of the training window when there are none (`news.training.keywords.KeywordClassifier`; on model v1's windows 8% of validation and 7% of test texts match nothing). The lexicon is a versioned file (`configs/keyword_lexicon.yaml`) baked into the `classifier-service` image, so the baseline needs no model file and no MLflow, runs in microseconds, and is the **production fallback** (4, Availability). The README also reports the majority class as a floor.

- *Advantages:* every decision is explained by its keywords; no model, MLflow or feature store.
- *Disadvantages:* hand-picked words; the lexicon ages with news vocabulary; ambiguous words (*match*, *final*, *best*).
- *Alternative considered:* the author's most frequent class over 30 days: strong (83% of an author's articles fall in one class, measured on 2026-10-23), but no answer for new authors, and it needs the online store, so it cannot be the fallback. The model uses this signal as a feature instead.

**Candidate: TF-IDF + logistic regression with author features** (scikit-learn).
- Text: headline, standfirst and the first 300 characters of the body (`text` of `article_features()`), word 1–2-grams in at least 2 training texts, sublinear TF, at most 50 000 terms.
- Metadata: hour and weekday of the request, log word count.
- Feature-store features: author history (below).
- The 13 numeric features are standardised; vectoriser and scaler are fitted on the training window only (`news.training.tfidf`).
- Multinomial logistic regression, `C = 1`; `class_weight` (none or balanced) is the one hyperparameter, chosen by macro-F1 on the validation window (model v1: balanced, 0.786 vs 0.782); the top class is the suggestion, the probabilities feed top-3 coverage and the confidence signal (6.6).

It trains in minutes on CPU, is near-deterministic (so `make reproduce` stays within tolerance), and one scikit-learn `Pipeline` goes into MLflow as a single model. Alternatives: linear SVM (no probabilities), Naive Bayes (poorly calibrated), sentence embeddings (better semantics, but a ~90 MB model and slower; fits Lab 3 better).

**Cold start.** A new newsroom has no labels of its own, but the first draft needs a suggestion. Because `newsroom-simulator` replays the Guardian corpus with Guardian times from 2026-07-01 (F11), the newsroom has a labelled history from the start, and model v1 is simply the first training run: `as_of` = 2026-10-01, every article with `final_at ≤ as_of` (Guardian articles of July–September, labelled with their mapped section), with the author features of `author_stats` at each example's time (decided 2026-11-30; earlier drafts trained v1 on the corpus files with corpus-computed author features, 7.1). Every later model is the same rule with a later `as_of`. `make entity-df SOURCE=parity` checks that these examples equal the corpus set article by article.

**Features and their serving-time source.**

| Feature | Entity | Computation | Training source | Serving source |
|---|---|---|---|---|
| `tfidf(headline + standfirst + body[:300])` | article | vectoriser fitted on the training window | `entity_df` from `clean.articles` | request body |
| `log_wordcount` | article | `log1p` of the number of words in `body`, counted by the shared feature code | same | request body |
| `request_hour`, `request_weekday` | article | UTC hour and weekday of the moment the model is asked | `event_timestamp` of the example (`suggested_at`, else `published_at`) | `requested_at` of the request |
| `author_class_share_30d_<class>` ×9 | author | share of the author's labelled articles over the last 30 days in each class | Feast offline store, point-in-time join at `suggested_at` | Feast online store, key = `author_id` |
| `author_articles_30d` | author | number of the author's labelled articles over the last 30 days | same | same |

An author without a row (`staff`, a new author, a row older than the 48 h TTL) gets `author_articles_30d = 0` and, as shares, the class prior of the training set (`AuthorDefaults`, fitted with the model and stored with it), in training and in serving alike.

**Feature table and point-in-time correctness.** `build_features` (every hour that brings new labels, and the run of the day's last hour, of `newsroom_cdc_hourly`) writes one row per author with a label in the last 30 days to `features.author_stats`, partition `event_date`, with `event_timestamp` = 00:00 UTC of the day after the data and `feature_version` (the version of the feature code). A row counts the articles of the author whose label was final before its `event_timestamp` (`final_at < event_timestamp`) and that were first published in the 30 days before it, so it never uses a label the system did not have. `staff`, the user of every article without a Guardian contributor, gets no row (decided 2026-11-30): its shares would mix hundreds of people; its articles behave like an unknown author's. `author_stats` is the Feast offline store; `materialize` copies the latest row of each author to the online store. Training passes `entity_df` to `get_historical_features`, which joins to each example the latest row with `event_timestamp` ≤ the example's `event_timestamp` (point-in-time); serving at that moment reads the same row. An unknown author, and `staff`, gets the global class prior and `author_articles_30d = 0`.

**Training/serving skew guard.** One function, `article_features()` in `news.features.article_features`, computes the model input from an `entity_df` (`training_dataset`) row or a `/v1/classify` request body: `ArticleInput` takes the same fields from both (the moment of the request is `event_timestamp` of the example and `requested_at` of the request), and the author values come as one argument, from the Feast offline store in training and the online store in serving, with the same defaults. `article_id`, `author_id` and the label are never features. Author features are defined once as the Feast feature view `author_stats` and served through one feature service (`section_classifier_v1`) for training and serving. A unit test asserts that the training row and the request of the same article give the same features. **Feature logging:** `classifier-service` writes the author features it was served, with the feature service name, into `prediction_log` (F7), so `monitor_daily` compares them with the values the point-in-time join gives the same article in training (training/serving skew, 6.6).

### 5.4 Experimentation and validation

**Split strategy: time-based, never random.** The same story produces near-duplicate articles over a few days, and vocabulary from a future event must not leak into training. The windows are whole UTC days of `published_at`, not shares of rows (decided 2026-12-01): the comparison window has the same length at every retraining, holds every weekday, and its boundaries do not move when one more article arrives (`news.training.split.TimeSplit`). For model v1 the windows below give 6 534 / 1 683 / 1 505 examples (67 / 17 / 15 %).

| Window | Period | Use |
|---|---|---|
| Train | 2026-07-01 → 2026-08-31 | Fit vectoriser and model v1 |
| Validation | 2026-09-01 → 2026-09-15 | Hyperparameters, class weights |
| Test (held out) | 2026-09-16 → 2026-09-30 | Single offline report for model v1, next to the keyword baseline |
| Replay | 2026-10-01 onwards | Replayed by the simulator through Newsroom; produces decisions |

Model v1 is trained with `as_of` = 2026-10-01, so it has never seen the articles from 2026-10-01 on, although the simulator replays them too. `make train AS_OF=2026-10-01` (`news.training.run`) fits both classifiers on these windows and prints the offline report below; the results are in 7.2.

**The training time `as_of`** (decided 2026-12-01) is a parameter of every training run, never the wall clock: `train_classifier` uses the end of its run's data interval, `make training-dataset AS_OF=…` the given time, `make reproduce` the `as_of` of the MLflow run. It must not be later than the end of the last hour loaded into `clean.articles` (read from the raw manifests: the newest complete raw hour, unless the newest hour with article changes is not in clean yet); a later one is refused, because a label final before it could still be on its way and the same `as_of` would later give another set. Without a value it is that end. The same `as_of` therefore always gives the same `entity_df`; `as_of` and the DVC hash of the exported `training_dataset` are logged with the run (5.2 "Versioning"). `news.features.training_dataset` joins the author features to `entity_df(as_of)` with Feast (5.3); measured on 2026-12-01 for model v1 (`as_of` 2026-10-01): 9 722 examples, 7 082 with author features, 2 640 without (1 026 `staff`, 268 before the first `author_stats` row on 3 July, 1 346 authors with no final label in the 30 days before).

**Retraining windows.** A retraining run at `as_of` splits `entity_df` by `published_at`: the **last 14 days of holdout publications** are the comparison window and are never trained on; the 7 days before them are the validation window; everything earlier is training data.

**Why the holdout.** Where the suggestion was shown, the label is partly the model's own answer (automation bias; the simulator does not model it: its publisher always picks the Guardian section). Measuring quality there rewards the model for being trusted, and training on it can teach the model its own mistakes. On the holdout (10% of articles, by hash of `article_id`), the publisher decided without a suggestion, so the label is independent. Quality metrics and the promotion decision use only holdout rows; the acceptance rate uses only shown rows. Assumption: ~25 holdout articles/day, so quality is read over 7-day windows.

**Leakage it prevents:**
- future events and vocabulary in training (time split);
- the same article on both sides of the split (all examples of an article are split by its `published_at`);
- author statistics with labels from the future (labels decided before `event_timestamp`, point-in-time join);
- the Guardian answer key reaching the model: the simulator never writes the section into the request, and the article id, which starts with the Guardian section (`science/2026/…`), is only a log key: no feature reads it, and a unit test asserts the feature columns;
- the model learning from its own suggestion: `suggested_section` is never an input.

**Offline metric.** Macro-F1 on the test window (or the holdout comparison window), plus per-class precision and recall, accuracy, top-3 coverage and the confusion matrix.

**Comparing a new model with the current one.** Both are scored on the same holdout comparison window. The challenger is promoted to `@champion` only if:
1. macro-F1 ≥ champion + 0.01;
2. no class recall drops by more than 0.05;
3. p95 latency in a load test ≤ 300 ms;
4. it beats the keyword baseline by ≥ 0.10 macro-F1;
5. a human approves (5.5).

Results are logged to MLflow; the comparison report is attached to the challenger's run.

**Registration** (`news.training.registry`, decided 2026-12-01). Every tracked model run is registered as a version of `news-section-classifier` with the tags `run_id`, `git_commit`, `git_dirty`, `data_version`, `as_of`, `feature_service`, `section_map_version`, `test_macro_f1`, `baseline_test_macro_f1`, `gain_over_baseline`. The first version gets `@champion` without a comparison only when it meets condition 4 and its run is from a clean commit (`git_dirty` false), so the champion can always be rebuilt; any other version gets `@challenger` and waits for conditions 1–5. Model v1 is version 4 `@champion`, released by `train_classifier` (run `bf41cec9c3e94407b27f25b95dca2c27`, commit `9f827cba`, gain +0.205, 2026-12-01); versions 1–3 were deleted because their commit had been rewritten and could not rebuild them.

### 5.5 Human in the loop

| Situation | Who | Action and expected response time |
|---|---|---|
| Every draft | Its writer or the admin (the simulator, or the admin in the demo) | Publishes with the suggested section or another one. Response time is the time as a draft (Assumption: minutes to hours). The chosen section is the label. |
| Holdout article | Publisher | Chooses a section without seeing a suggestion. The publisher is not told which articles are in the holdout. |
| Drift or quality alert | On-call ML engineer (in this project: the repository owner) | Receives a Grafana alert by e-mail and opens the Evidently report within 1 working day. Decides: ignore (news-cycle spike), update the section map, or start retraining. Decision logged in `docs/incidents.md`. |
| Model promotion | Model owner | Reviews the challenger-vs-champion report in MLflow, moves the `@champion` alias by hand and restarts `classifier-service`; the new pod loads the new `@champion` at startup. The automatic gate (5.4) only proposes. |
| Rollback | Model owner | Points `@champion` back to the previous version and restarts `classifier-service`. |
| New section | Model owner | Adds it to `configs/section_map.yaml` and the `sections` table (migration). Until then Guardian articles of that section are left out of training and replay. |
| Takedown | Model owner | Deletes the article in Newsroom; CDC carries the delete to the lakehouse, where the article and its history are removed (6.5). |

---

## 6 Implementation

### 6.1 High-level design

#### System context

```mermaid
flowchart LR
  GAPI["The Guardian Open Platform API<br/>synthetic world: real articles,<br/>authors and sections"]
  SIM["newsroom-simulator<br/>loads drafts, publishes"]
  PEOPLE["Admin, the demo user<br/>(newsroom-web in the browser)"]
  SYS["Newsroom<br/>newsroom-web, article-service, classifier-service,<br/>CDC lakehouse, training, monitoring"]
  OC["On-call ML engineer and model owner<br/>(the repository owner)"]
  GAPI -->|"daily corpus"| SYS
  SYS -->|"corpus for replay"| SIM
  SIM -->|"same public API as people"| SYS
  PEOPLE -->|"HTTPS + JWT"| SYS
  SYS -->|"drafts with suggested section"| PEOPLE
  SYS -->|"drift and quality alerts by e-mail"| OC
  OC -->|"promotion approval, rollback, section map"| SYS
```

#### Data flow on the seven layers

```mermaid
flowchart TB
  subgraph L1["1 Data ingestion"]
    GAPI["Guardian Content API"] --> GD["Airflow DAG guardian_corpus_daily<br/>or Update Guardian data"]
    GD --> CORP[("data/external/guardian/date=D<br/>JSON as received, written once, DVC")]
    CORP --> SIMU["newsroom-simulator"]
    SIMU -->|"POST /articles, publish"| ART["article-service<br/>RBAC, status machine, CRUD"]
    WEB["newsroom-web<br/>admin demo page"] -->|"login, suggest, publish, correct section"| ART
    WEB -->|"Publish all"| SIMU
    ART -->|"plain INSERT / UPDATE"| DB[("PostgreSQL newsroom<br/>current state only")]
    DB -.->|"every commit"| WAL[["WAL + logical slot lake_cdc"]]
  end
  subgraph L2["2 Preprocessing and transformation: DAG newsroom_cdc_hourly"]
    EX["extract<br/>peek slot, decode pgoutput, prediction_log interval;<br/>raw once per hour, then advance slot"]
    BR[("raw/newsroom, raw/inference<br/>partitioned by commit hour, written once")]
    QG{{"QUALITY GATE<br/>validate: schema contract,<br/>continuity of lock_version, > 5% fails"}}
    TL["transform + load<br/>typed versions by event time,<br/>MERGE into event_date"]
    SI[("clean: articles (versions)<br/>view decisions")]
    FB["build_features<br/>days touched by new labels"]
    QC["quality_check<br/>freshness, slot lag, row counts"]
  end
  subgraph L3["3 Feature store: Feast"]
    OFF[("Offline store = features.author_stats<br/>author × day, feature_version")]
    ON[("Online store<br/>PostgreSQL inference")]
  end
  subgraph L4["4 Training pipeline"]
    ED["entity_df<br/>label decisions from clean.articles"]
    TRN["Airflow DAG train_classifier<br/>keyword baseline + TF-IDF logistic regression"]
    VER{{"VERSION POINT<br/>dvc add training_dataset (and corpus),<br/>dvc push to MinIO"}}
  end
  subgraph L5["5 Registry and deployment"]
    REG[("MLflow Registry<br/>news-section-classifier<br/>@champion / @challenger")]
  end
  subgraph L6["6 Inference"]
    CLS["classifier-service<br/>POST /v1/classify, real-time"]
    PL[("PostgreSQL inference<br/>prediction_log")]
  end
  subgraph L7["7 Monitoring and retraining loop"]
    MON["Airflow DAG monitor_daily<br/>Evidently reports"]
    MM[("monitoring_metrics")]
    PROM["Prometheus"]
    GRAF["Grafana<br/>dashboards and alert rules"]
  end
  WAL --> EX
  PL --> EX
  EX --> BR --> QG
  QG -->|"pass"| TL --> SI --> FB
  QG -->|"fail: run red, nothing reaches clean"| MM
  EX -.->|"advance"| WAL
  FB --> QC
  FB -->|"event_date partition"| OFF
  SI -->|"one label per article:<br/>section at published_at + 24 h"| ED
  ED ==>|"TRAINING PATH<br/>point-in-time join at event_timestamp"| OFF
  OFF ==>|"training_dataset"| TRN
  OFF ==>|"SERVING PATH<br/>materialize daily"| ON
  TRN -->|"training_dataset snapshot"| VER
  CORP --> VER
  TRN -->|"log run, register"| REG
  REG -->|"load @champion at startup"| CLS
  ART -->|"admin: suggest now, timeout 1 s"| CLS
  DB -->|"drafts without a suggestion, every 5 s"| SW["suggestion-worker"]
  SW -->|"classify, timeout 1 s"| CLS
  SW -->|"store suggestion if lock_version unchanged"| DB
  ON -->|"get_online_features"| CLS
  CLS -->|"every request, with served author features"| PL
  CLS -->|"latency, requests, fallback"| PROM
  ART -->|"no-suggestion share, acceptance counter"| PROM
  SI -->|"decisions"| MON
  BR -->|"raw/inference"| MON
  MON --> MM --> GRAF
  PROM --> GRAF
  GRAF -->|"alert e-mail"| OCE["On-call ML engineer"]
  MON -->|"trigger retraining"| TRN
```

The three required marks:
1. **Version point:** every training run exports the `training_dataset` it read (point-in-time join of `entity_df` and `author_stats`, built only from data that passed the quality gate) to `data/training/`, adds it to DVC and pushes it, as `guardian_corpus_daily` does for the corpus. Every MLflow run is tagged with the resulting hash.
2. **Quality gate:** `validate` in `newsroom_cdc_hourly`, before anything reaches clean.
3. **Where training and serving diverge:** the offline side of Feast feeds `train_classifier` through point-in-time joins at each example's `event_timestamp` (`suggested_at` for a publication); the online side, materialised to PostgreSQL `inference`, feeds `classifier-service`. Both hold the same daily rows, so a value read online equals the value a point-in-time join returns for the same moment; `prediction_log` records the served values, so the claim is measured (6.6).

#### Deployment, first draft

```mermaid
flowchart TB
  subgraph DEV["Developer laptop: Docker Desktop"]
    subgraph COMPOSE["Docker Compose (Lab 2)"]
      MINIO["MinIO pgsty/silo: lake, dvc, mlflow, media<br/>→ S3 / Cloud Storage / Blob Storage"]
      PG["PostgreSQL 16, wal_level=logical<br/>newsroom, inference, airflow, mlflow<br/>→ RDS / Cloud SQL / Azure DB for PostgreSQL"]
      AF["Airflow 3.3.1 LocalExecutor: CDC, corpus, features,<br/>training, monitoring DAGs<br/>→ MWAA / Cloud Composer / Fabric Airflow job"]
      MLF["MLflow 3.16.1<br/>→ SageMaker with MLflow / Vertex AI / Azure ML"]
      ARTS["article-service: Go, Huma, pgx, goose<br/>→ pod on EKS / GKE / AKS"]
      SWS["suggestion-worker: same Go image<br/>→ pod on EKS / GKE / AKS"]
      SIMS["newsroom-simulator<br/>→ pod on EKS / GKE / AKS"]
      WEBS["newsroom-web: nginx 1.27.5, page + API proxy<br/>→ CloudFront + S3 / Cloud CDN + Cloud Storage / Front Door + Blob"]
    end
    subgraph MK["Minikube 1.33.1, Kubernetes 1.30.0 (Lab 4) → EKS / GKE / AKS"]
      CAPI["classifier-service: FastAPI + model<br/>image tagged with the commit → ECR / Artifact Registry / ACR"]
      MONS["Prometheus + Grafana<br/>→ CloudWatch / Cloud Monitoring / Azure Monitor"]
    end
    DVCC["DVC 3.67.1 client, remote on MinIO<br/>→ S3 / GCS / Azure Blob remote"]
  end
  GH["GitHub: repository + Actions CI"]
  GAPI2["Guardian Content API (external)"]
  GAPI2 --> AF
  AF -->|"read slot lake_cdc"| PG
  AF -->|"raw, clean, features"| MINIO
  AF --> MLF
  AF --> DVCC
  DVCC --> MINIO
  MLF --> PG
  MLF --> MINIO
  SIMS --> ARTS
  WEBS -->|"/auth, /articles"| ARTS
  WEBS -->|"/simulator/"| SIMS
  ARTS --> PG
  ARTS --> CAPI
  SWS --> PG
  SWS --> CAPI
  CAPI --> PG
  CAPI --> MLF
  MONS -->|"scrape"| CAPI
  MONS -->|"scrape"| ARTS
  GH -.->|"code"| DEV
```

Until Lab 4, `classifier-service` runs in Docker Compose next to `article-service`; Lab 4 moves both services and monitoring to Minikube. Evidently is a Python library, not a service: `monitor_daily` runs it inside Airflow, writes the numbers to `monitoring_metrics` and logs each HTML report to the MLflow experiment `monitoring`.

### 6.2 Infra

| Component | Role in this system | Local (pinned) | AWS | GCP | Azure |
|---|---|---|---|---|---|
| Product service | `article-service`: articles, statuses, RBAC, creates unknown writers, asks the classifier on the admin's request; with `suggestion-worker`, the only writer of database `newsroom` | Go 1.26 (`services/article-service`): `net/http` with Huma v2 (OpenAPI 3.1 generated from the Go types), pgx v5, goose v3 SQL migrations embedded in the binary. One distroless image (non-root, no shell) with four commands (`serve`, `worker`, `migrate`, `seed`); `suggestion-worker` runs `worker` as its own container; in Compose the one-shot jobs `article-migrate` and `article-seed` (creates `admin` and `staff`) run before `article-service`, whose healthcheck calls `/ready` (database ping); `/healthz` is liveness; JSON request logs (`log/slog`). Pod on Minikube in Lab 4 | Amazon EKS | GKE | AKS |
| Model service | `classifier-service`: loads `@champion`, serves `POST /v1/classify`, `/healthz`, `/ready`, `/metrics`; writes `prediction_log` | Container on Minikube | Amazon EKS | GKE | AKS |
| Simulator | `newsroom-simulator` (Go, `services/newsroom-simulator`): loads the Guardian corpus as drafts and publishes them through the public API (edits later, F11); `serve` gives the demo site its `/simulator/` API (`POST /simulator/publish-all`, `POST /simulator/corpus/update` and `POST /simulator/oltp/sync`, `POST /simulator/oltp/init` and `POST /simulator/lakehouse/init` start background jobs; *Init OLTP* calls `POST /admin/reset` with the admin's token and then syncs; *Init lakehouse* (needs `ALLOW_RESET=true` and `AIRFLOW_ADMIN_PASSWORD` for the simulator) triggers the manual Airflow DAG `lakehouse_init` through the Airflow REST API and follows the run: pause `newsroom_cdc_hourly`, delete its runs, drop and recreate the slot `lake_cdc`, delete `raw/newsroom`, `staging`, `clean` and `features` in the bucket `lake`, unpause (the next run takes a new snapshot); a clean start is *Init OLTP*, then *Init lakehouse*, while *Init OLTP* alone reaches the lakehouse as ordinary DELETEs; *Sync OLTP* creates, through `POST /articles`, a draft for every corpus article in scope that the database lacks, so an existing id answers 200 and a rerun creates nothing; it never publishes and never calls the Guardian API; `GET /simulator/jobs/current` reports them, `GET /simulator/status` shows the corpus period from `_corpus.json`, `GET /simulator/lakehouse/status` the latest run of `newsroom_cdc_hourly` from Airflow); it also downloads the corpus (`corpus`) and versions it with DVC: `dvc pull` when the container starts with an empty corpus, `dvc add` and `dvc push` after an update that added days. Assumption: the DVC pointer the container rewrites is committed to git by a person, so the container mounts `.git` read-only | Go binary on `python:3.13-slim` with DVC 3.67.1 (pins from `uv.lock`) | Pod on EKS | Pod on GKE | Pod on AKS |
| Demo site | `newsroom-web`: the admin's page: a *Data* panel (the corpus period from `GET /simulator/status` with *Update Guardian data*; the database period from `GET /articles/summary` with *Sync OLTP* and *Init OLTP*; a lakehouse line with *Init lakehouse*; a line that says whether the database covers the corpus; the current job of `newsroom-simulator`, with every job button locked while it runs), then tabs *In draft* and *Published* with *Publish all*; nginx serves it and forwards `/auth/login` and `/articles` to `article-service` and `/simulator/` to `newsroom-simulator`, so page and APIs share one origin | `nginx:1.27.5-alpine` container | CloudFront + S3 | Cloud CDN + Cloud Storage | Front Door + Blob Storage |
| Database | One server, one database per owner: `newsroom` (product, current state), `inference` (`prediction_log`, Feast online store, `monitoring_metrics`), `airflow`, `mlflow`. Separate databases so each service owns its schema, user and backup (database per service) | PostgreSQL 16 (`pgvector/pgvector:pg16` image, ready for Lab 3), `wal_level = logical` | Amazon RDS | Cloud SQL | Azure Database for PostgreSQL |
| Change data capture | Logical replication slot `lake_cdc` (`pgoutput`) and publication `newsroom_cdc` on `newsroom`, read in batch by `newsroom_cdc_hourly` | PostgreSQL logical replication + psycopg (or dlt `pg_replication`) in Airflow | AWS DMS (CDC from RDS) | Datastream | Azure Data Factory CDC |
| Object storage | Buckets: `lake` (raw, clean, features), `dvc` (Guardian corpus, training snapshots), `mlflow`, `media` | MinIO-compatible `pgsty/silo` | Amazon S3 | Cloud Storage | Blob Storage |
| Table format | Delta tables `clean.articles` (partition `event_date`, written by merge on the version key) and `features.author_stats` (partition `event_date`, the Feast offline store, written by partition overwrite); DuckDB view `clean.decisions`; `VACUUM` monthly and after takedowns | Delta Lake, Python `deltalake` 1.6.6 (no Spark); DuckDB for queries | Delta tables on S3, queried by Athena | BigLake Delta tables on Cloud Storage | Delta tables on ADLS Gen2 (Microsoft Fabric) |
| Data versioning | Guardian corpus and the `training_dataset` of each training run; data version = DVC hash | DVC 3.67.1 + dvc-s3 3.3.0, remote on MinIO | S3 remote | GCS remote | Azure Blob remote |
| Orchestrator | DAGs `guardian_corpus_daily`, `newsroom_cdc_hourly` (`extract`, `validate`, `transform`, `load`, `build_features`, `quality_check`), `train_classifier`, `monitor_daily` | Apache Airflow 3.3.1, LocalExecutor (image `docker/airflow`: `apache/airflow:3.3.1-python3.13` plus `deltalake` and `duckdb`, the package `news` mounted from `src/`; `train_classifier` runs its steps in the trainer image `docker/trainer` (exactly `uv.lock`, the code and `GIT_COMMIT` of one commit) through `DockerOperator` and `docker-proxy`, the only holder of `docker.sock`, reachable from `airflow-scheduler` alone; in Lab 4 the same image runs under `KubernetesPodOperator`; one-shot `airflow-init`, then `api-server` on :8083, `scheduler`, `dag-processor`; metadata in the database `airflow`; FAB auth manager, so the UI password is stored only as a hash; the execution-API JWT secret and the Fernet key come from `.env`) | Amazon MWAA | Cloud Composer | Apache Airflow job in Microsoft Fabric |
| Tracking and registry | Runs, metrics, lineage tags; model `news-section-classifier` with aliases | MLflow 3.16.1 (PostgreSQL backend, MinIO artifacts) | SageMaker with MLflow | Vertex AI Experiments and Model Registry | Azure ML with MLflow |
| Feature store | Feature view `author_stats`; feature service `section_classifier_v1` | Feast 0.66.0 with the DuckDB offline store, which reads the Delta log (offline: `features.author_stats`; online: PostgreSQL `inference`); registry: a local file of `feature_repo/`, rebuilt by `make feast-apply` | SageMaker Feature Store | Vertex AI Feature Store | Azure ML managed feature store |
| Container registry | Images tagged with the commit | Minikube built-in registry | Amazon ECR | Artifact Registry | Azure Container Registry |
| Kubernetes cluster | Runs both services and monitoring in Lab 4 | Minikube 1.33.1 (Kubernetes 1.30.0, docker driver, 4 GB) | Amazon EKS | GKE | AKS |
| Model and data monitoring | Input, prediction and quality reports inside `monitor_daily` | Evidently (Python library) | SageMaker Model Monitor | Vertex AI Model Monitoring | Azure ML model monitoring |
| Metrics and dashboards | Prometheus scrapes both services and the PostgreSQL exporter (slot lag); Grafana shows dashboards and sends all alerts | Prometheus, Grafana, `postgres_exporter` | Amazon CloudWatch | Cloud Monitoring | Azure Monitor |
| Local runtime | Runs the Lab 2 services together | Docker Desktop + Docker Compose | — | — | — |
| Code and CI | Repository, lint and test CI | GitHub + GitHub Actions | same | same | same |
| External data source | Corpus for the simulator and the parity check of training examples | The Guardian Open Platform Content API | — | — | — |

There is no message broker. Kafka with Debezium would stream the same WAL changes within seconds, but the only consumer is an hourly ETL, so Airflow reads the slot itself (7.1). Lab 3 adds a vector index (pgvector in the same PostgreSQL) and an LLM; this table is revised then.

### 6.3 Performance

| Item | Budget | Basis |
|---|---|---|
| Online throughput | 1 req/s sustained, 5 req/s burst | Assumption: ~250 drafts/day, peaks ~30/hour; the simulator's speed-up is a parameter |
| Classification latency | p95 ≤ 300 ms, p99 ≤ 800 ms end to end | TF-IDF + linear model ≈ few ms; online store lookup ≈ 10–20 ms; the rest is network and JSON |
| Classification call | 1 s timeout on `/v1/classify`; `suggestion-worker` polls every 5 s, 20 drafts per round | A draft gets its suggestion within ~5 s; a failed call is retried in the next round (F3) |
| CDC run | ≤ 5 min per hourly run | Assumption: ~4 versions per article × ~250 articles/day × ~15 KB per full row ≈ 15 MB of changes/day, ~1 MB per hour |
| WAL retention | ≤ 1 GB held by the slot | `max_slot_wal_keep_size`; at ~15 MB/day the cap covers weeks of DAG downtime |
| Training | ≤ 30 min on 4 CPU cores | ~17k corpus articles plus accumulated decisions, sparse linear model |
| Ingestion | Corpus 1–2 API calls/day (one-off backfill: 250 calls over 2026-07-01 → 2026-11-26); takedown check ~35 calls/week; backfill ≤ 400 calls/day | Rate-limit headroom (4) |
| Storage | Corpus ≤ 1 GB, lakehouse ≤ 2 GB for the course | Assumption: ~10 KB per corpus article, full rows in raw |

**Online for the product, batch for everything else.**
- **Online, but off the request path.** The publisher needs the suggestion when the draft is opened, not when it is saved, so saving never calls the model: `suggestion-worker` classifies drafts in the background within seconds, and only the admin's explicit `POST /articles/{id}/suggest` calls it synchronously. The worker reads its queue from the `articles` table itself (drafts without a suggestion, a partial index), so no broker or task queue is needed; an LLM in Lab 3 would use the same worker with a longer timeout.
- **No batch scoring.** Every draft is classified by the worker, including the holdout (computed, not shown), so `prediction_log` already covers all articles with the champion of the moment. Champion/challenger comparison scores both models offline on the holdout window (5.4).
- **Batch CDC instead of a stream.** The label exists in the application at once; the lakehouse sees it within 2 h. Nothing downstream (training weekly, features daily, monitoring daily) needs it sooner, so a streaming pipeline would add services without changing any result (7.1). The live acceptance rate comes from a Prometheus counter, not from the lakehouse.

### 6.4 Security

- **Secrets.**
  - `GUARDIAN_API_KEY`, PostgreSQL and MinIO credentials, `LAKE_CDC_PASSWORD`, `JWT_SECRET`, `ADMIN_PASSWORD` and `WRITER_PASSWORD` live in `.env`, which is git-ignored; `.env.example` with empty values is committed.
  - Airflow reads them as connections and variables; in Lab 4 they become Kubernetes Secrets.
  - Lint and test CI needs no secrets. The daily Guardian contract check (`guardian-contract.yml`) reads `GUARDIAN_API_KEY` from the GitHub environment `guardian`, which only `main` may use, never from a workflow file.
- **Users and roles.** Two roles, `writer` and `admin`. The seed job creates `admin` (password `ADMIN_PASSWORD`) and `staff`; every other writer is created by `article-service` when the admin first creates a draft for that author. Each `users` row stores a bcrypt hash (cost 10, a random salt per row) of its password: writers share `WRITER_PASSWORD`, so their hashes still differ, and nobody logs in as a writer in the demo. `POST /auth/login` takes `user_id` and password and returns a JWT (HS256, `JWT_SECRET` of at least 32 bytes, issuer `article-service`, 12 h lifetime) carrying `user_id` and `role`; a wrong password gets 401 without saying whether the user exists, and a missing, forged or expired token gets 401 before the request is validated. Assumption: one shared writer password is acceptable for a simulation in which writers never log in; **authorisation is enforced**: `article-service` checks role and ownership on every request (a writer edits and publishes only own articles; only the admin acts for others and creates writers), independent of what the UI shows.
- **Database users, least privilege.** `article-service` owns `newsroom`; `classifier-service` owns `inference`; the CDC task logs in as `lake_cdc`: `REPLICATION`, `SELECT` on `articles` and `sections` and on the published columns of `users` only (never `password_hash`), so the pipeline cannot write product data or read password hashes (`make cdc-setup`, `news.cdc.CdcRole`); Airflow and MLflow each own their database.
- **Service to service.** `classifier-service` is reachable only inside the cluster (or through `kubectl port-forward`). Assumption: a static bearer token from a Kubernetes Secret on `POST /v1/classify` is enough for the course; `article-service` reads it as `CLASSIFIER_TOKEN`, next to `CLASSIFIER_URL`. Secrets are masked when settings are logged.
- **Supply chain.** Dependencies pinned in `uv.lock` and `go.sum`; base images pinned by tag; images tagged with the commit hash; ruff, gofmt, go vet and tests in pre-commit and CI. The `article-service` image is distroless and runs as non-root.
- **Guardian key protection.** Only `guardian_corpus_daily` uses the key, sent in the `api-key` header, never in a URL; 401/403, 404 and a used-up daily quota (429 with `X-RateLimit-Remaining-Day: 0`) are raised at once and alert instead of retrying in a loop; only a per-minute 429 waits `RateLimit-Reset` seconds, and 5xx are retried with backoff; each run has a call budget (300 by default); the key is never logged.

### 6.5 Data privacy

- **Personal data.** `users` holds names and contributor tags of journalists taken from public Guardian bylines, plus `admin` and `staff`; the only secret is a password hash; there are no e-mails or reader behaviour logs. Article texts are public journalism that mentions named people. `published_by` identifies who published (the admin in the simulation and the demo, or the writer); it is the only personal attribute in the lakehouse besides the author id.
- **Minimisation.** The corpus request asks only for the fields in 5.2; contributor e-mails, bios and social handles are not requested. Author features keep only aggregates (counts and shares).
- **Retention.** Corpus and lakehouse are kept for the course duration plus 3 months, then deleted. Assumption: storing article text for non-commercial research is within the Open Platform terms (Guardian staff confirmed student projects are allowed).
- **Takedowns and deletes.** A weekly task of `guardian_corpus_daily` asks `/search?ids=…` for the ids downloaded in the last 7 days (50 ids per call, ~35 calls); a missing id is treated as taken down. The article is deleted from the corpus and, if it was replayed, from Newsroom by a takedown command of `article-service` (Assumption: an operator command, not an operation of the public API; built together with the takedown task); CDC carries the delete, and the lakehouse removes the article and all its versions (Delta `DELETE`, then `VACUUM`). A removal outranks reproducibility; older DVC versions still hold the article until the retention limit.
- **No redistribution.** Corpus and lakehouse never go into the Git repository or a public bucket.

### 6.6 Monitoring and alarms

First draft; Lab 4 makes it real.

**What is logged.**
- Every classification to `inference.prediction_log`: `article_id`, `input_hash`, `top_section`, `scores`, `model_version`, `fallback_used`, `latency_ms`, `ts`, `feature_service` and `served_features` (the author feature values read from the online store; Google's Rules of ML, rule 29).
- Every publication and correction, as a row version captured by CDC, in `clean.decisions`.
- Request metrics of both services, the suggestion lag of `suggestion-worker`, the share of drafts without a suggestion and an acceptance counter to Prometheus; slot lag from `pg_replication_slots` through `postgres_exporter`.
- Pipeline results (quality gate outcome, row counts, freshness) and the daily drift and quality numbers of `monitor_daily` to `inference.monitoring_metrics`. Grafana alert rules read both sources.

**Metrics and thresholds.**

| Signal | Metric | Threshold | Window | Alert to |
|---|---|---|---|---|
| Freshness | now − newest `committed_at` in `clean.articles` | > 2 h | checked hourly | On-call ML engineer (e-mail) |
| CDC slot lag | WAL held by `lake_cdc` (`pg_current_wal_lsn() − confirmed_flush_lsn`), or time since the slot last advanced | > 256 MB or > 3 h | 5 min | On-call |
| Quality gate | `validate` failed | any failure | per run | On-call |
| Corpus volume | Articles first published on D (`published_on_day` in the manifest) vs median of the previous 28 days; the partition size itself is not used, because one bulk metadata update can add thousands of old articles to a day (measured: 2 581 on 2026-11-11) | < 50% or > 200% | daily | On-call |
| Unmapped sections | Share of corpus articles whose section is neither mapped nor excluded | > 5% | daily | Model owner updates the section map |
| No suggestion | Share of drafts without a suggestion at publication | > 1% | 1 h | On-call |
| Suggestion lag | Age of the oldest draft without a suggestion (`suggestion-worker` gauge) | > 5 min | 5 min | On-call |
| Prediction drift | Jensen–Shannon distance of the predicted-class distribution vs the training window | > 0.1 | 7-day rolling | On-call |
| Input drift | Evidently drift share on text length, vocabulary (TF-IDF) and author mix, from `raw/inference` | > 0.3 | 7-day rolling | On-call |
| Confidence | Share of predictions with top probability < 0.5 | > 25% | daily | On-call |
| Acceptance rate | Shown suggestions kept at publication | drop > 10 points vs the 7-day mean | daily | On-call |
| Holdout quality | Macro-F1 on holdout publications | < baseline + 0.05, or drop > 0.05 from the test score | 7-day rolling | On-call → triggers `train_classifier` |
| Acceptance gap | Acceptance rate − holdout accuracy | > 5 points | 7-day rolling | Model owner: possible automation bias |
| Corrections | Share of published articles re-sectioned later | > 2% | 7-day rolling | Model owner |
| Fallback use | Share of `fallback_used = true` | > 1% | 1 h | On-call |
| Training/serving skew | Share of published articles whose `served_features` differ from the values the point-in-time join returns for the same article and `event_timestamp` (rule 37 of Google's Rules of ML) | > 1% | daily | Model owner |
| Service | p95 latency; 5xx rate | > 300 ms (classify), > 200 ms (product); > 1% | 5 min | On-call |
| API limits | Guardian HTTP 403/429 responses | any | per run | On-call |

**Who receives alerts.** Grafana alerting sends an e-mail to the on-call ML engineer (the repository owner). Retraining is triggered automatically by the holdout quality rule; promotion still needs approval (5.5).

### 6.7 Cost

**Course setup: $0 cloud spend.** Labs 1–5 run on a laptop (Docker Compose, Minikube) with a free Guardian developer key. The figures below answer a different question: what would it cost to run the managed column of 6.2 in a real cloud?

**Revision note (2026-11-24).** The calculator estimates were made for the Lab 1 design on 2026-10-20 and are kept as entered. The Newsroom revision changes little in cost: `article-service` and `newsroom-simulator` are small pods on the existing Kubernetes nodes, the CDC runs inside Airflow, and the extra PostgreSQL databases share the same instance. The managed CDC services of 6.2 (AWS DMS, Datastream, Data Factory CDC) are not priced, because the self-hosted CDC in Airflow costs nothing extra. Assumption: totals change by less than 5%; to be re-checked if the system leaves the laptop.

**How the estimate was made.**
- Each component of 6.2 was entered into the official calculator of each cloud on 2026-10-20: [AWS Pricing Calculator](https://calculator.aws/#/), [Google Cloud Pricing Calculator](https://cloud.google.com/products/calculator), [Azure Pricing Calculator](https://azure.microsoft.com/en-us/pricing/calculator/).
- Sizing follows 6.3: ~250 articles/day, 1 req/s, raw ≤ 5 GB, one training run per week of ≤ 30 min on 4 vCPU, a daily drift job.
- Saved estimates:
  - AWS: [public estimate link](https://calculator.aws/#/estimate?id=96339b91c26160458899ac5e0dea97e5d9e6fd7c), valid for one year.
  - Google Cloud: [estimate summary](https://cloud.google.com/products/calculator/estimate-preview/CiRlZjBiMjBiMi1jNjcyLTRlZTEtYTIxYS0wODlkNWQ5NWU1ZDkQAQ%3D%3D).
  - Azure: sharing requires a login, so the calculator exports are committed: [`cost/azure-estimate.xlsx`](cost/azure-estimate.xlsx) (with managed Airflow) and [`cost/azure-estimate-adf.xlsx`](cost/azure-estimate-adf.xlsx) (Data Factory instead of Airflow).

**Assumptions.**
- Assumption: region Frankfurt (AWS eu-central-1, GCP europe-west3, Azure Germany West Central). It is close to the Guardian's European audience and is the same region in all three clouds.
- Assumption: on-demand prices, 730 h/month, USD, before tax.
- Assumption: no free tier, credits, committed-use discounts or support plan. One environment, no high availability.
- Assumption: data transfer is negligible at this volume and is left out, except for load balancer processing.
- Calculator limitations:
  - The Azure Monitor block reset its region to East US every time it reloaded, so that one line ($1.26) uses East US prices.
  - The GKE line does not apply the GKE free-tier credit for one zonal cluster.
- Assumption: managed Airflow on Azure is an Apache Airflow job in Microsoft Fabric.
  - Data Factory's Workflow Orchestration Manager, the earlier managed Airflow, accepts no new instances since 2026-01-01 ([Microsoft docs](https://learn.microsoft.com/azure/data-factory/airflow-pricing)).
  - A small custom pool (always on, needed for a 24/7 scheduler) uses 5 capacity units (CU), and Microsoft names F8 as the minimum capacity for it ([Airflow compute in Fabric](https://learn.microsoft.com/fabric/data-factory/apache-airflow-compute), [pricing](https://learn.microsoft.com/fabric/data-factory/pricing-apache-airflow-job)). The calculator prices Fabric as the whole F8 capacity.

**Monthly estimate per component (USD).**

| Component (6.2) | AWS | Google Cloud | Azure |
|---|---|---|---|
| Object storage, 20 GB + requests | S3: 0.85 | Cloud Storage: 0.75 | Blob Storage (Hot, LRS): 0.81 |
| PostgreSQL, smallest burstable instance, 20 GB | RDS db.t4g.small, Single-AZ: 29.75 | Cloud SQL db-g1-small: 34.74 | Flexible Server B1ms, 32 GiB minimum disk: 18.91 |
| Orchestrator, always on | MWAA, Small environment: **357.80** | Managed Service for Apache Airflow Gen 3 (formerly Cloud Composer), Small: **406.95** | Microsoft Fabric F8 capacity for an Apache Airflow job, small custom pool: **1,284.80** |
| Tracking and registry | SageMaker managed MLflow, small tracking server 24/7: **638.51** | No managed MLflow: MLflow runs on the GKE nodes; Vertex AI Model Registry has no separate charge: 0 | MLflow tracking is built into the Azure ML workspace: 0 |
| Feature store | SageMaker Feature Store, on-demand (10k writes, 100k reads): 0.60 | Vertex AI Feature Store (listed as "Agent Platform" in the calculator), 1 online serving node 24/7: **255.50** | Azure ML managed feature store; online store Azure Cache for Redis C0: 16.06 |
| Training and drift jobs | SageMaker Training 4 × 0.5 h ml.m5.xlarge + Processing 30 × 0.25 h ml.m5.large: 3.85 | Vertex AI Training 4 × 0.5 h n1-standard-4: 0.56 (drift job runs on GKE) | Azure ML compute D4s v3, 10 h: 2.30 |
| Kubernetes: control plane + 2 nodes (2 vCPU, 8 GB) + disks | EKS 73.00 + 2 × t3.large 145.87: 218.87 | GKE zonal cluster + 2 × e2-standard-2: 206.25 | AKS Standard tier + 2 × D2s v5: 245.70 |
| Container registry, 10 GB | ECR: 1.00 | Artifact Registry: 0.95 | ACR Basic: 5.00 |
| Metrics, logs, alerts | CloudWatch: 19.17 | Cloud Logging + Monitoring: 0.05 | Azure Monitor: 1.26 |
| Load balancer in front of `classifier-service` | ALB: 19.94 | Cloud Load Balancing, regional: 40.18 | Load Balancer Standard: 18.26 |
| **Total per month** | **1,290.34** | **945.93** | **1,593.09** |
| Total per year | 15,484 | 11,351 | 19,117 |

Azure without Airflow: replacing the Fabric line with Data Factory pipelines, billed per activity run ($3.55), gives **$311.84/month** ([`cost/azure-estimate-adf.png`](cost/azure-estimate-adf.png)). It is not like-for-like: every Airflow DAG would be rewritten as a Data Factory pipeline.

**The product services and CDC cost nothing extra.** `article-service`, `classifier-service` and `newsroom-simulator` are small pods on the existing nodes, CDC is an Airflow task, and there is no message broker to price.

**What the numbers say.**
- **The model itself is almost free.**
  - Training and drift jobs cost under $5/month in every cloud, and storage is under $1.
  - This matches the guiding principle: a simple model with a cheap, reproducible rebuild.
- **The bill comes from always-on managed control planes.**
  - Three components that are idle almost all day account for 70–81% of every total:
    - managed Airflow: $358–407 on AWS and Google Cloud, $1,285 on Azure;
    - the managed MLflow server on AWS: $639;
    - the online feature store node on GCP: $256.
  - Our DAGs run for minutes per day, and the model is called about 250 times a day.
- **Azure is the most expensive like-for-like, and the cheapest without Airflow.**
  - Managed Airflow on Azure only runs inside a Fabric capacity, sold in fixed sizes. Airflow needs 5 CU, so the smallest fitting size is F8, and 3 of its 8 CU are paid for but unused.
  - Everything else on Azure is cheap: MLflow tracking is free inside the Azure ML workspace, and the feature store's online store is a $16 Redis cache.
  - Switching to Data Factory brings Azure to $312, but only by giving up Airflow.
- **Kubernetes is the floor.**
  - The cluster with two small nodes costs $206–246 in every cloud.
  - The control-plane fee ($73 on EKS, GKE and AKS Standard) is a large part of that floor.

**Cheaper variant: managed basics, self-hosted MLOps tools.**
- This variant runs Airflow, MLflow and Feast on the Kubernetes cluster, as they already run locally. Only object storage, PostgreSQL, the registry and the cluster stay managed, and one more node is added for the extra pods.
- Derived from the calculator line items above:
  - AWS: 1,290 − 358 (MWAA) − 639 (MLflow) − 1 (Feature Store) + 73 (third t3.large) ≈ **$366/month**.
  - Google Cloud: 946 − 407 (Airflow) − 256 (Feature Store) + 67 (third e2-standard-2) ≈ **$350/month**.
  - Azure: 1,593 − 1,285 (Fabric) − 16 (Redis) + 86 (third D2s v5) ≈ **$378/month**.
- With this variant all three clouds cost about the same, ~$350–380/month.
- Price of the variant: we operate Airflow and MLflow ourselves, including upgrades, backups of their PostgreSQL schemas, and on-call.

**Decision (Assumption, revisited in Lab 4).** If the system leaves the laptop, the self-hosted variant on any cloud is the default at this scale: ~$350–380/month, against $946–1,593/month for the fully managed setups. Azure with Data Factory ($312) is cheaper still, but it replaces Airflow and would mean rewriting the pipelines.
- Managed Airflow pays off once there are many DAGs or several teams.
- Managed MLflow and an online feature store node pay off once traffic is far above ~250 requests/day.
- A first step down in cost is spot or preemptible nodes for the batch workloads, together with the GKE free-tier credit.

**Calculator screenshots and what each line is for.** Each screenshot is followed by its calculator lines: the plan entered, the job it does in this system (components of 6.2), and why that plan was chosen. Line names (`mlops-…`) are the custom names typed into the calculators.

**AWS Pricing Calculator: $1,290.34/month** ([public estimate](https://calculator.aws/#/estimate?id=96339b91c26160458899ac5e0dea97e5d9e6fd7c))

![AWS Pricing Calculator estimate](cost/aws-estimate.png)

| Calculator line | Plan entered | What it does in our system | Why this plan | USD/month |
|---|---|---|---|---|
| Amazon RDS for PostgreSQL, `mlops-postgres` | db.t4g.small, Single-AZ, 20 GB general-purpose SSD | One instance with separate databases `newsroom` (product), `inference` (prediction log, Feast online store, monitoring metrics), `airflow` and `mlflow`, as in 6.2 | Smallest burstable class: the load is a few hundred writes a day. Single-AZ because high availability is out of scope (assumptions above) | 29.75 |
| Amazon S3, `mlops-lake` | S3 Standard, 20 GB, PUT and GET requests | Raw JSON, clean and feature Parquet, MLflow artifacts, DVC remote | Standard class, because training and drift jobs read the data every day. 20 GB covers the 5 GB raw ceiling plus derived layers and artifacts | 0.85 |
| Amazon MWAA, `mlops-airflow` | Small environment, minimum 1 worker, 730 h | Runs the DAGs `guardian_corpus_daily`, `newsroom_cdc_hourly`, `train_classifier`, `monitor_daily` | Smallest environment class. A few DAGs that run for minutes a day need no more. The environment cannot be stopped, so it is billed 24/7 | 357.80 |
| Amazon EKS, `mlops-eks` | 1 cluster, standard support | Kubernetes control plane for `classifier-service` and monitoring (Lab 4) | One cluster for one environment | 73.00 |
| Amazon EC2, `mlops-eks-nodes` | 2 × t3.large (2 vCPU, 8 GB), on-demand, Linux | Worker nodes of the EKS cluster | 8 GB per node covers the local 4 GB Minikube budget with headroom. Two nodes, so one node restart does not stop serving | 145.87 |
| Amazon ECR, `mlops-images` | 10 GB stored | Images of `classifier-service` tagged with the commit | Billed per GB, and 10 GB keeps the recent image history | 1.00 |
| Amazon CloudWatch, `mlops-observability` | Metrics, log ingestion, alarms | Latency, throughput and freshness metrics and alerts (Prometheus and Grafana locally) | Pay per use, no fixed fee | 19.17 |
| Amazon SageMaker, `mlops-sagemaker` | Managed MLflow, small tracking server 24/7 (638.51); Training 4 × 0.5 h ml.m5.xlarge and Processing 30 × 0.25 h ml.m5.large (3.85); Feature Store on-demand, 10k writes and 100k reads (0.60) | Experiment tracking and the model registry; weekly training; the daily drift job; the feature store for `author_stats` | Smallest MLflow server size. Training on 4 vCPU for ≤ 30 min, per 6.3; drift on 2 vCPU. Feature Store on-demand, because ~250 reads a day are far too few for provisioned capacity | 642.96 |
| Elastic Load Balancing, `mlops-ingress` | 1 Application Load Balancer | HTTPS entry point to `classifier-service` (`POST /v1/classify`, health checks) | ALB, because the API is HTTP with path versioning | 19.94 |

**Google Cloud Pricing Calculator: $945.93/month** ([estimate summary](https://cloud.google.com/products/calculator/estimate-preview/CiRlZjBiMjBiMi1jNjcyLTRlZTEtYTIxYS0wODlkNWQ5NWU1ZDkQAQ%3D%3D); the calculator with the share dialog: [`cost/gcp-calculator.png`](cost/gcp-calculator.png))

![Google Cloud Pricing Calculator estimate](cost/gcp-estimate.png)

| Calculator line | Plan entered | What it does in our system | Why this plan | USD/month |
|---|---|---|---|---|
| Managed Airflow Gen 3 (formerly Cloud Composer) | Small environment; 1 scheduler, 1 worker, 1 web server, 1 triggerer, 1 DAG processor; 730 h | Runs the Airflow DAGs | Smallest environment size, not highly resilient | 406.95 |
| Feature Store (listed under "Agent Platform") | Optimized online serving, 1 node, 730 h | Serves `author_stats` to `classifier-service` at request time | Online serving needs at least one node running 24/7. The offline store lives in Cloud Storage, already counted | 255.50 |
| GKE (Kubernetes Engine) | 1 zonal cluster; 2 × e2-standard-2 (2 vCPU, 8 GB); 30 GB balanced boot disk; regular provisioning | Runs `classifier-service`, monitoring, the MLflow server (no managed MLflow on Google Cloud) and the daily drift job | Zonal cluster, because multi-zone HA is out of scope. Node size matches the other clouds | 206.25 |
| PostgreSQL (Cloud SQL) | Enterprise edition, db-g1-small (1 vCPU, 1.7 GB), 20 GB SSD, no HA | Same shared instance and databases as on AWS | Smallest shared-core instance that fits four light workloads | 34.74 |
| Cloud Load Balancing | Regional, 1 forwarding rule, 1 proxy instance, ~1 GB processed | HTTPS entry point to `classifier-service` | Regional, because all users and services are in one region | 40.18 |
| Artifact Registry | 10 GB, Europe | Images of `classifier-service` | Same image history as on AWS | 0.95 |
| Cloud Storage | Standard, regional europe-west3, 20 GB, 0.2 million Class B operations | Data lake, MLflow artifacts, DVC remote, Feature Store offline data | Standard class for data read daily; regional, next to the compute | 0.75 |
| Training (Vertex AI) | n1-standard-4 (4 vCPU, 15 GB), 1 node, 4 jobs × 0.5 h | Weekly training of the classifier | 4 vCPU and ≤ 30 min per run, per 6.3 | 0.56 |
| Cloud Logging and Cloud Monitoring | 5 GB of logs; 50 metrics on 5 resources | Logs, metrics and alerts | Within the free allotments, so the charge is near zero | 0.05 |

**Azure Pricing Calculator: $1,593.09/month** (full page; exported as [`cost/azure-estimate.xlsx`](cost/azure-estimate.xlsx))

![Azure Pricing Calculator estimate](cost/azure-estimate.png)

| Calculator line | Plan entered | What it does in our system | Why this plan | USD/month |
|---|---|---|---|---|
| Microsoft Fabric, `mlops-airflow` | F8 capacity (8 CU), pay-as-you-go, 730 h | Hosts the Apache Airflow job (small custom pool) that runs the Airflow DAGs | The only managed Airflow on Azure today. A small always-on pool uses 5 CU, and Microsoft names F8 as its minimum capacity, so F4 (4 CU) would be too small | 1,284.80 |
| Azure Database for PostgreSQL, `mlops-postgres` | Flexible Server, Burstable B1ms (1 vCore), 32 GiB Premium SSD, LRS | Same shared instance and databases as on AWS | Smallest burstable size. 32 GiB is the smallest disk the service offers | 18.91 |
| Storage Accounts, `mlops-lake` | Block blob, General Purpose v2, Hot tier, LRS, 20 GB, about 270k operations | Data lake, MLflow artifacts, DVC remote, offline feature store | Hot tier, because the data is read daily; LRS, because the data can be re-collected from the Guardian API | 0.81 |
| Azure Kubernetes Service, `mlops-aks` | Standard tier (with SLA), 1 cluster; 2 × D2s v5 (2 vCPU, 8 GB); 2 × E4 managed disks | Runs `classifier-service` and monitoring (Lab 4) | Standard tier, so the control plane has an uptime SLA, as on EKS and GKE. Node size matches the other clouds | 245.70 |
| Azure Machine Learning, `mlops-aml-jobs` | D4s v3 (4 vCPU, 16 GB), 10 h pay-as-you-go | Weekly training (4 × 0.5 h) and the daily drift job (30 × 0.25 h); the workspace also provides MLflow tracking and the model registry at no charge | Compute is billed only while jobs run. 9.5 h of jobs rounded up to 10 h | 2.30 |
| Azure Cache for Redis, `mlops-feature-online` | Basic tier, C0 (250 MB), 730 h | Online store of the Azure ML managed feature store | Smallest cache. Basic has no SLA, which is acceptable because features can be recomputed from the offline store | 16.06 |
| Azure Container Registry, `mlops-images` | Basic tier, 10 GB included, no extra egress | Images of `classifier-service` | Lowest tier. It already includes the 10 GB we need | 5.00 |
| Load Balancer, `mlops-ingress` | Standard tier, 1 rule, 1 GB processed | Entry point to `classifier-service` on AKS | Standard tier is required for AKS clusters | 18.26 |
| Azure Monitor | 0.17 GB of logs per day, metric alerts on 10 resources (East US prices, see assumptions) | Logs, metrics and alerts | Pay per use, matching our low volumes | 1.26 |

Without Airflow, Azure costs $311.84/month: the Fabric line is replaced by Data Factory pipelines billed per activity run ($3.55). Screenshot: [`cost/azure-estimate-adf.png`](cost/azure-estimate-adf.png); export: [`cost/azure-estimate-adf.xlsx`](cost/azure-estimate-adf.xlsx).

### 6.8 Integration points

| Party | Direction | Owner | Contract |
|---|---|---|---|
| Guardian Content API | Upstream (corpus) | Guardian News & Media | REST/JSON over HTTPS; developer key, non-commercial terms. Rate limit: 500 calls/day and 60 calls/min, measured from `x-ratelimit-limit-day` and `x-ratelimit-limit-minute` (2026-10-25). Schema changes are not announced, so the corpus loader checks the response schema and the requested fields on every page. |
| Admin (demo), writers and `newsroom-simulator` | Upstream and downstream (product API) | Project | `article-service` REST API, JWT bearer: `POST /auth/login` (`user_id`, password); `POST /articles` (writer for self; admin with `id` and `author {id, name}`, an unknown author becomes a writer; an existing id returns 200 with the stored article instead of 201, so a rerun creates nothing); `GET /articles?status=draft\|published`; `GET /articles/summary` (admin: drafts and published articles, and the first and last date in the article ids, shown on the admin page next to the corpus period of `newsroom-simulator`; Assumption: the date in a Guardian id is the first publication day in London time, close enough to the UTC corpus days for a period line); `POST /admin/reset` (admin, and only when article-service runs with `ALLOW_RESET=true`, a local-demo switch that is off by default: deletes every article and every user except `admin` and `staff` in one transaction, keeps the sections, answers the counts; 403 when off; each deleted row is a DELETE in the WAL, so CDC sees it like any change); `GET /articles/{id}` (draft with its suggestion); `PUT /articles/{id}` (draft text, `If-Match: lock_version`, 409 on conflict); `POST /articles/{id}/suggest` (admin, draft only: calls the model now, stores and returns the suggestion; 503 if the classifier fails); `POST /articles/{id}/publish` with `final_section` (enum of the 9 sections: a drop-down in Swagger UI); `PATCH /articles/{id}` (published only: text and/or section, `If-Match`). The id in the path is URL-encoded, because Guardian ids contain `/` (`science%2F2026%2Fnov%2F20%2F…`). Invalid transition → 409, wrong role or not the owner → 403, input that breaks the schema → 422, an edit that changes nothing → 422, a missing or invalid token or wrong password → 401; errors are RFC 9457 problem details (`application/problem+json`). **The contract is code-first:** the OpenAPI 3.1 document is generated by Huma from the Go request and response types, committed as `services/article-service/api/openapi.yaml` (`make openapi`), and `make lint` fails if it is stale, so every API change shows up as a diff of that file. Swagger UI shows it (`make docs`, and `/docs` on the running service). The holdout flag and the model version are not in the responses (5.4). The simulator uses only this API. `/healthz` and `/ready` are probes outside the contract. |
| `suggestion-worker` and `article-service` → `classifier-service` | Internal (online) | Project | `POST /v1/classify`, JSON in `{article_id, headline, standfirst, body, author_id, requested_at}` (`article_id` is a log key only, never a feature; `author_id` = `users.id`, an unknown author gets default author features), JSON out `{top_section, scores, top3, model_version, fallback_used}` (`model_version` is a string; a response with an unknown section or without a version is treated as a failure). p95 ≤ 300 ms; caller timeout 1 s; on any failure, or while `CLASSIFIER_URL` is not set, the draft stays without a suggestion and the worker retries (F3); unknown fields ignored; versioned by path (`/v1/`). |
| On-call ML engineer | Downstream (alerts) | Repository owner | E-mail from Grafana with the rule name, current value, threshold and a link to the dashboard or Evidently report. |

**Internal contract: the CDC stream.** The lakehouse depends on the shape of `articles`, `users` and `sections`. Columns are only added through goose migrations of `article-service` in this repository, never renamed or dropped without a new version of `clean.articles`; the publication `newsroom_cdc`, `REPLICA IDENTITY FULL` on `articles` are part of the migration history, so a fresh database gets them automatically; the role and the slot `lake_cdc` are created by the CDC pipeline on its first run.

**Internal contract: the model registry.** `train_classifier` (in the `trainer` image) and `make register` write versions of `news-section-classifier` in MLflow; `classifier-service` (step 10, Lab 4) only reads `models:/news-section-classifier@champion`. A version carries the tags `data_version`, `git_commit`, `as_of`, `run_id`, `test_macro_f1`, and its pyfunc takes the `/v1/classify` fields plus the author features and returns `top_section`, `scores`, `top3`. The serving side never trains and never moves an alias; `@champion` moves only by a human decision (5.5), so a new version cannot reach users by itself.

**Internal contract: `prediction_log`.** One row per request; columns are only added. `monitor_daily` and the CDC DAG read it by time interval (`ts`).

### 6.9 Risks and uncertainties

| Risk | Likelihood / impact | Mitigation |
|---|---|---|
| Scope: building a CMS eats the time of the MLOps work | High / high | Thin vertical slices (7.4); no frontend until the whole path works; the simulator and plain HTTP requests replace the UI |
| Synthetic decisions are not real publishing behaviour | Certain / medium | The simulator's behaviour (always the Guardian section, no automation bias) is stated in F11 and the README; conclusions are about the system's mechanics, not about real editors |
| Automation bias inflates the acceptance rate and contaminates labels | High / high | 10% holdout; quality and promotion only on holdout; acceptance-gap alert (6.6) |
| The Guardian answer key leaks into the model (via the request, the article id, which starts with the Guardian section, or features) | Medium if unchecked / high | The simulator sends only the article fields; the article id is only a log key; a unit test asserts the feature columns |
| CDC slot not read (DAG down), WAL grows | Medium / medium | `max_slot_wal_keep_size = 1GB`; slot-lag alert; if the cap is exceeded the slot is invalidated: recreate it and take a new initial snapshot |
| Long text missing from CDC update events (TOAST) | Certain without the setting / high | `REPLICA IDENTITY FULL` on `articles`; an integration test updates only `status` and checks that `body` is in the event |
| Schema change breaks the CDC transform | Medium / medium | Migrations only through goose (`article-service`); `transform` reads the table description from the stream; `validate` fails on an unexpected schema |
| Guardian key not issued, revoked, or limits stricter than assumed | Medium / high | Corpus in DVC, so the project runs without live calls; documented fallback dataset (BBC News All-Time) |
| Section taxonomy change | High over months / medium | Versioned section map; unmapped share monitored |
| Concept drift (new events, news cycles) | High / medium | Daily drift and holdout quality monitoring, weekly retraining, champion/challenger gate |
| Class imbalance | High / medium | Macro-F1, class weights, per-class recall floor |
| Few holdout labels (~25/day) give noisy quality numbers | High / medium | 7-day windows; the holdout share is a parameter |
| Local resources (8 GB RAM) too small for the full stack | Medium / medium | Services started per lab; Minikube capped at 4 GB; no broker |
| Guardian terms on storing content | Low–medium / high | Non-commercial student use; private storage only; retention limit; weekly takedown check |

---

## 7 Appendix

### 7.1 Alternatives

| Alternative | Pros | Cons | Decision |
|---|---|---|---|
| **Lab 1 design: classify Guardian articles directly** (`guardian-poller` calls the API every 5 min; labels from the Guardian section after an emulated 24 h delay; SCD2 of Guardian versions) | No application to build; real editorial labels | The model has no user and no action; the label is emulated; the editor's decision, acceptance and automation bias cannot be observed | Replaced on 2026-11-24 by Newsroom; the Lab 1 text is in the Git history (commit `c82bda3`) |
| **History in OLTP**: append-only `article_events` / `article_revisions`, `publishing_decisions` tables, or trigger-based audit tables | Full history without WAL settings; simple SQL | History needed only by analytics lives in the product database; more tables, code or triggers; tables grow forever | Rejected: OLTP holds current state only; history comes from the WAL |
| **Transactional outbox** (an events table written in the same transaction, read by the ETL or by a relay to Kafka) | Explicit, versioned events; standard pattern with a broker | Without a broker it is a history table in OLTP by another name; with a broker it needs Kafka | Rejected |
| **SCD2 columns in clean** (`valid_to`, `is_current` stored by `MERGE`, or computed by a `LEAD` view `clean.articles_scd2`) | A current-row filter without a window function; other engines see the validity range | Stored: every run rewrites the partition of each article's previous version, often an older hour, and a rerun must keep `valid_to` right; as a view: a second name for the same rows. No reader needs them | Rejected (2026-11-30): `clean.articles` keeps versions with `valid_from`; the current state is the last version |
| **A stored table of label decisions** (`features.training_rows`, later `label_events`: one row per publication or correction, partitioned by hour) | Ready examples; per-hour reconciliation with clean | The result of one query over `clean.articles`, kept twice; not a feature table (no entity × time) and read by training only | Rejected (2026-11-30): `entity_df` is built from `clean.articles` at training time; the `training_dataset` it gives is versioned by DVC |
| **A separate daily DAG `build_features_daily`** | Own schedule | Second DAG on the same clean data; its feature table sits outside the DAG with the quality check | Replaced (2026-11-30) by the task `build_features` of `newsroom_cdc_hourly`, run in the day's last hour |
| **Snapshots by `updated_at`** (dbt-snapshot style: copy changed rows each run, SCD2 by comparison) | No database configuration | Two edits within one run collapse into one; deletes are invisible | Rejected (kept only for the small `sections` table as a full dump if needed) |
| **Debezium + Kafka (streaming CDC)** | Seconds of latency; many consumers; industry standard | Kafka and Kafka Connect: two JVM services in 4–8 GB of RAM; offsets and duplicates; one consumer needs none of it | Rejected; revisit when two or more consumers need changes within seconds |
| **Managed CDC** (AWS DMS, GCP Datastream, Azure Data Factory CDC) | No CDC code to run | Cloud only | Named as the cloud equivalent (6.2) |
| **Event sourcing** (events as the source of truth, state derived) | Complete history by construction | Too complex for a CRUD product; every read needs a projection | Rejected |
| **Text in S3/MinIO, key in the database** | Smaller rows | Two systems without one transaction (an article without text, or text without an article) | Rejected: text in a `text` column; MinIO for images only |
| **Visibility flags** (`is_visible_to_editor`, `is_visible_to_customer`) instead of a status | Simple | Meaningless combinations; transitions not checked | Rejected: status state machine |
| **Return to the writer, rejection and unpublishing** (`request-changes`, `reject`, `unpublish`; statuses `rejected`, `unpublished`) | Closer to a real newsroom; an article can be sent back or taken off the site | Five states instead of three; an article can be classified several times, and `clean.decisions` must pick the last suggestion before publication | Rejected (2026-11-25) to keep the course scope small; a published article is edited instead of unpublished |
| **Editorial review with three roles** (writers submit, editors review a queue and publish, readers read; `draft → in_review → published`) | Closer to a real newsroom; the label is a second person's decision | One more status, a review queue, editor and reader accounts and their seeding; in a simulation the "editor" is the same program as the "writer" | Replaced on 2026-11-28 by `draft → published` with roles `writer` and `admin`: the publisher (writer or admin) keeps or changes the suggestion, which keeps acceptance, corrections and the holdout |
| **Surrogate ids with `external_ref`** (`bigint` keys in `users` and `articles`, the Guardian id in a unique `external_ref` column) | Ids independent of the source; short integer keys in URLs | Two keys for one thing; the simulator needs an `Idempotency-Key` and a lookup to find an article again; seeded demo users collided with corpus authors on `external_ref` | Rejected (2026-11-28): the Guardian ids are the keys; the article id never becomes a feature because it starts with the section |
| **Classification inside the save request** (`POST /articles` and `PUT` call the model synchronously, an Airflow DAG `backfill_suggestions` fills the gaps every 10 min) | The suggestion exists as soon as the save returns | Saving a draft waits up to 1 s for the model and the product path depends on it; the gaps are filled only every 10 min; the admin cannot ask again for one article | Replaced on 2026-11-28 by `suggestion-worker` polling drafts every 5 s plus an on-demand `POST /articles/{id}/suggest` |
| **A task queue or notifications for the worker** (Celery/RQ with Redis, or PostgreSQL `LISTEN/NOTIFY`) | No polling; the worker starts at once | One more service, or a notification that is lost while the worker is down and must be sent on every write | Rejected: the queue is the set of drafts without a suggestion (partial index), read without locks; a duplicate classification is harmless because the write is guarded by `lock_version`; nothing is lost when the worker restarts |
| **Daily batch scoring of all articles** | One model version over a whole day | Every draft is already classified when it is saved, including the holdout | Rejected |
| **BBC News All-Time** instead of the Guardian corpus | No key, monthly Parquet | Frozen since 2025-06-28; ~30% duplicates; no authors | Rejected as primary; fallback (6.9) |
| **HuffPost News Category** | Open licence, measured drift | Headline + ~20 words only; no new data | Rejected |
| **Fine-tuned transformer** instead of TF-IDF + logistic regression | Usually higher accuracy | GPU or slow CPU training; harder to reproduce; quality is not graded | Deferred |
| **`article-service` in Python (FastAPI, SQLAlchemy, Alembic)**, like the ML code | One language in the repository; shared tooling (uv, ruff, pytest) | The product is an ordinary typed web service with no ML code; Go gives one static binary, a small image and explicit SQL | Rejected (2026-11-24): `article-service` and the `newsroom` schema are written in Go; everything ML and data stays in Python. The two meet only through HTTP (`/v1/classify`) and the database (CDC) |
| **Design-first contract**: `openapi.yaml` written by hand, Go handlers checked against it (kin-openapi) or generated from it (oapi-codegen) | Contract agreed before code; plain `net/http` handlers | The YAML and the code can drift unless a test compares every response; about 1 000 lines of YAML to keep by hand | Rejected (2026-11-24) in favour of code-first with Huma: the document is generated from the same types the handlers use, and the committed copy is checked in `make lint`. Annotation-based generation (`swaggo/swag`) was also rejected: comments are not checked by the compiler and it emits Swagger 2.0 |
| **A user service with accounts, password reset or OAuth** | Realistic login | Not a course topic; roles are enforced anyway | Rejected: `users` rows with bcrypt hashes (one admin, writers with a shared password), JWT with role |
| **No feature store** | Simpler | No point-in-time author features; skew risk | Rejected: Feast `author_stats` |
| **Replay at the time of the replay** (Guardian articles get `created_at`/`published_at` = now, clean partitioned by commit hour) | No time parameters in the API; the commit is the only clock | Newsroom stops looking like the Guardian: an article of July is published in November, `author_stats` for July–November is empty, the cold-start set and newsroom live on two timelines, and after a reset the whole history happens at the snapshot | Rejected 2026-11-30: replay with Guardian times, clean by event time (5.2 "Two clocks") |
| **A second feature table from the corpus** (`author_stats_corpus`) | No change to OLTP or the pipeline | Two definitions of one feature, training–serving skew by design; hides the timeline bug instead of fixing it | Rejected 2026-11-30 |
| **clean partitioned by the hour of the event** | The same grain as raw | A replay puts hundreds of days into one commit hour: thousands of tiny partitions per run | Rejected: `event_date` |
| **Section corrections at any time**, each a new label (`label_source` publication / correction, the latest label per text) | Late corrections still teach the model | Several examples per article, a `LAG` rule, labels that change past `author_stats` rows months later, no moment when a training set is final | Rejected 2026-11-30: the section is final 24 h after publication, one label per article (F4) |
| **A separate cold-start set** trained from the corpus files, with author features computed from the corpus | No dependency on the replay | Two sources of one example, two definitions of one feature (training–serving skew) | Rejected 2026-11-30: the replay with Guardian times makes v1 the first training run of the newsroom (5.4) |
| **`staff` as an author in `author_stats`** | No special case | It is every article without a Guardian contributor (332 in 30 days on 2026-11-30): its class shares describe the whole unsigned stream, not a person | Rejected 2026-11-30: no row; prior and 0 instead |
| **Spark** as the engine of clean and features, or the Spark offline store of Feast | The industry standard for big data; Databricks-like | A JVM with 1–2 GB per task on one machine for megabytes of data; delta-spark jars pinned to the Spark version; S3A settings for MinIO; the Feast Spark store is in `contrib` | Rejected (2026-11-30): `deltalake` writes, DuckDB reads; the Delta tables stay readable by Spark if the data grows |
| **Feast `file` offline store** over the Delta folder | The default; no extra dependency | Reads every Parquet file in the folder, also files a partition overwrite removed: after a rerun of `build_features` it returned the stale row (tested 2026-11-30) | Rejected: DuckDB offline store, which reads the Delta log; MinIO through an in-memory DuckDB secret (`news.feature_store`) |

### 7.2 Experiment results

Model v1 (`as_of` = 2026-10-01, windows of 5.4: 6 534 train / 1 683 validation / 1 505 test examples), measured on 2026-12-01 with `make train AS_OF=2026-10-01`. Every example of v1 is a holdout example (no suggestion was shown before a model existed), so the test window is also the holdout comparison window.

| Model | Validation macro-F1 | Test macro-F1 | Test accuracy | Test top-3 |
|---|---|---|---|---|
| Keyword baseline (`configs/keyword_lexicon.yaml`) | 0.584 | **0.588** | 0.639 | 0.836 |
| TF-IDF + logistic regression, `class_weight` none | 0.782 | — | — | — |
| TF-IDF + logistic regression, `class_weight` balanced (chosen) | 0.786 | **0.793** | 0.825 | 0.946 |

Against the targets of 2: the model beats the baseline by +0.205 (target ≥ +0.10) and misses the absolute target of 0.80 by 0.007. Model quality is not the point of this project, so the target stays as written and the gap is reported, not tuned away on the test window.

Test F1 per class (model / baseline): sport 0.956 / 0.785, screen 0.824 / 0.608, lifestyle 0.820 / 0.550, arts 0.808 / 0.713, politics 0.778 / 0.578, environment 0.778 / 0.532, business 0.769 / 0.434, science-tech 0.748 / 0.553, society **0.658** / 0.541. The model's largest confusions on test: arts → screen (15) and → lifestyle (14), lifestyle → society (10) and society → lifestyle (12), environment → business (10): neighbouring sections whose Guardian boundaries are editorial rather than lexical.

MLflow (experiment `news-section-classifier`, DAG `train_classifier` with `as_of` 2026-10-01, 2026-12-01): parent run `d97931a01b9e4ddda60551ea4b3a6310`, nested runs `keyword` `0dcb37e1d07e4961815fb04e1f515fce` and `tfidf` `bf41cec9c3e94407b27f25b95dca2c27` (version 4 `@champion`); `data_version` `74bd89661bab2c1a278875b3b67726cc`, `git_commit` `9f827cba`, `git_dirty` false; `make train AS_OF=2026-10-01 TRACK=1` gives the same numbers. Assumption: holdout results of retrained models are added here as they run.

### 7.3 Performance results

Placeholder. Filled in Lab 4: measured latency and throughput of `classifier-service` and `article-service` on Minikube, CDC run durations, monitoring screenshots.

### 7.4 Milestones

| Lab | What it adds to this system |
|---|---|
| Lab 2 | Docker Compose stack (PostgreSQL with logical replication, MinIO, Airflow, MLflow); Guardian corpus DAG and DVC; `article-service` with the schema, status machine and RBAC; `suggestion-worker`; `newsroom-simulator` (`load`, `publish`, `replay-edits`); CDC DAG `newsroom_cdc_hourly` into raw, clean (one row per version) and features with the quality gate; `author_stats` feature table (Feast); keyword baseline and TF-IDF model (model v1 at `as_of` 2026-10-01), tracked and registered in MLflow with data version and commit; tests in CI. |
| Lab 3 | An LLM component over the corpus: retrieval of similar earlier articles (pgvector) to explain a suggestion and answer the admin's questions, with a retrieval and answer evaluation set and versioned prompts. |
| Lab 4 | `classifier-service` with `prediction_log` and the holdout; both services and monitoring on Minikube with probes; Prometheus, Grafana, Evidently in `monitor_daily`; an injected drift crossing a threshold and reaching the on-call e-mail; one command to bring the system up. |
| Lab 5 | A publishing-assistant agent with `retrieve` and `predict` tools: works through the drafts, explains low-confidence suggestions with retrieval and drafts a summary; it may not publish, change a section or move `@champion`; traces and a 10-task evaluation. |
