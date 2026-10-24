// Package api declares the HTTP contract of newsroom-simulator (design F11, 6.2) with Huma. All paths
// live under /simulator/, which newsroom-web forwards here, so the page, article-service and the
// simulator share one origin. Long operations start a background job (202); the page polls
// GET /simulator/jobs/current. The OpenAPI document is generated from this code and committed as
// api/openapi.yaml.
package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/articleapi"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/jobs"
)

// Title and Version name the API in the OpenAPI document.
const (
	Title   = "Newsroom newsroom-simulator"
	Version = "0.1.0"
)

// LocalServer is newsroom-web, the only way to the simulator in Docker Compose.
const LocalServer = "http://localhost:8082"

// bearerAuth is the security scheme: the JWT of article-service, passed on as is.
const bearerAuth = "bearerAuth"

// Backend is what the operations need from the rest of the service; a fake in tests.
type Backend interface {
	Authorize(ctx context.Context, token string) error
	PublishAll(token string) jobs.Task
	UpdateCorpus() jobs.Task
	SyncOLTP(token string) jobs.Task
	InitOLTP(token string) jobs.Task
	InitLakehouse() jobs.Task
	Lakehouse(ctx context.Context) (Lakehouse, error)
	Status() (Status, error)
	CorpusDays() (int, error)
}

// Status is the corpus as the admin panel shows it: its period from _corpus.json, the DVC version
// and whether DVC and the Guardian key are configured.
type Status struct {
	Corpus         corpus.State `json:"corpus"`
	DVCVersion     string       `json:"dvc_version,omitempty" doc:"md5 of data/external/guardian.dvc, the data version"`
	DVCEnabled     bool         `json:"dvc_enabled"`
	GuardianKeySet bool         `json:"guardian_key_set"`
}

// Lakehouse is the lakehouse line of the admin panel, read from Airflow: the hourly CDC DAG, whether
// it is paused, its latest run and how many runs it has.
type Lakehouse struct {
	AirflowSet bool          `json:"airflow_set" doc:"AIRFLOW_ADMIN_PASSWORD is set for newsroom-simulator"`
	AllowReset bool          `json:"allow_reset" doc:"ALLOW_RESET=true: Init lakehouse may run"`
	CDCPaused  bool          `json:"cdc_paused" doc:"newsroom_cdc_hourly is paused"`
	Runs       int           `json:"runs" doc:"Runs of newsroom_cdc_hourly Airflow keeps"`
	LastRun    *LakehouseRun `json:"last_run,omitempty"`
}

// LakehouseRun is the latest run of newsroom_cdc_hourly.
type LakehouseRun struct {
	RunID       string `json:"run_id"`
	State       string `json:"state"`
	IntervalEnd string `json:"data_interval_end,omitempty" doc:"End of the hour the run wrote"`
}

// LakehouseOutput is the answer of GET /simulator/lakehouse/status.
type LakehouseOutput struct {
	Body Lakehouse
}

// StatusOutput is the answer of GET /simulator/status.
type StatusOutput struct {
	Body Status
}

// Server implements the operations over a backend and a job runner.
type Server struct {
	backend Backend
	jobs    *jobs.Runner
}

// NewServer returns the handlers over backend and runner.
func NewServer(backend Backend, runner *jobs.Runner) *Server {
	return &Server{backend: backend, jobs: runner}
}

// AuthInput carries the bearer token of the admin who pressed the button.
type AuthInput struct {
	Authorization string `header:"Authorization" doc:"Bearer <JWT of article-service>"`
}

// HealthOutput is the answer of the health probe.
type HealthOutput struct {
	Body struct {
		Status     string `json:"status" enum:"ok"`
		CorpusDays int    `json:"corpus_days" doc:"Complete Guardian partitions under CORPUS_ROOT"`
	}
}

// JobOutput is one job.
type JobOutput struct {
	Body jobs.View
}

// Config returns the Huma configuration: OpenAPI 3.1, Swagger UI at /simulator/docs and the
// document at /simulator/openapi.yaml, errors as RFC 9457 problem details.
func Config() huma.Config {
	config := huma.DefaultConfig(Title, Version)
	config.Info.Description = "Buttons of the newsroom-web admin panel that use the Guardian corpus, the answer key article-service never sees (docs/design.md F11). Reached only through newsroom-web; acts with the caller's token."
	config.Servers = []*huma.Server{{URL: LocalServer, Description: "Docker Compose, through newsroom-web"}}
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		bearerAuth: {Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
	}
	config.OpenAPIPath = "/simulator/openapi"
	config.DocsPath = "/simulator/docs"
	config.DocsRenderer = huma.DocsRendererSwaggerUI
	config.CreateHooks = nil
	config.SchemasPath = ""
	return config
}

// New mounts the operations of s on mux and returns the Huma API.
func New(mux *http.ServeMux, s *Server) huma.API {
	api := humago.New(mux, Config())
	Register(api, s)
	return api
}

// Spec returns the OpenAPI document as YAML, built without a backend.
func Spec() ([]byte, error) {
	return New(http.NewServeMux(), &Server{}).OpenAPI().YAML()
}

// Register adds the nine operations to api.
func Register(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "health", Method: http.MethodGet, Path: "/simulator/healthz", Tags: []string{"probes"},
		Summary:     "Liveness and the size of the corpus",
		Description: "Open, no token: the container healthcheck calls it.",
	}, s.Health)
	huma.Register(api, huma.Operation{
		OperationID: "publishAll", Method: http.MethodPost, Path: "/simulator/publish-all", Tags: []string{"jobs"},
		Summary:       "Publish every draft under its Guardian class",
		Description:   "The \"Publish all\" button. Checks the token with article-service, then starts a job that publishes every current draft under the class of its Guardian section, whatever the suggestion; drafts not in the corpus stay drafts. Returns the job at once; poll GET /simulator/jobs/current. 409 while another job runs.",
		DefaultStatus: http.StatusAccepted,
		Security:      []map[string][]string{{bearerAuth: {}}},
		Errors:        []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusBadGateway},
	}, s.PublishAll)
	huma.Register(api, huma.Operation{
		OperationID: "corpusStatus", Method: http.MethodGet, Path: "/simulator/status", Tags: []string{"corpus"},
		Summary:     "The Guardian corpus: period, missing days, DVC version",
		Description: "Open, no token. Reads _corpus.json at the corpus root (computed from the partitions when the file is missing).",
	}, s.Status)
	huma.Register(api, huma.Operation{
		OperationID: "updateCorpus", Method: http.MethodPost, Path: "/simulator/corpus/update", Tags: []string{"corpus", "jobs"},
		Summary:       "Download the missing Guardian days and push the new DVC version",
		Description:   "The \"Update Guardian data\" button. Checks the token with article-service, then starts a job: every missing day up to yesterday (UTC) from the Guardian API, at most 300 calls, then dvc add and push when days were added. The newsroom database is not touched. 409 while another job runs.",
		DefaultStatus: http.StatusAccepted,
		Security:      []map[string][]string{{bearerAuth: {}}},
		Errors:        []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusBadGateway},
	}, s.UpdateCorpus)
	huma.Register(api, huma.Operation{
		OperationID: "syncOltp", Method: http.MethodPost, Path: "/simulator/oltp/sync", Tags: []string{"oltp", "jobs"},
		Summary:       "Create a draft for every corpus article the newsroom database lacks",
		Description:   "The \"Sync OLTP\" button. Checks the token with article-service, then starts a job over every corpus day: POST /articles for each article in scope; existing ids answer 200 and are counted as existing. Only drafts are created; the Guardian API is not called. 409 while another job runs.",
		DefaultStatus: http.StatusAccepted,
		Security:      []map[string][]string{{bearerAuth: {}}},
		Errors:        []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusBadGateway},
	}, s.SyncOLTP)
	huma.Register(api, huma.Operation{
		OperationID: "initOltp", Method: http.MethodPost, Path: "/simulator/oltp/init", Tags: []string{"oltp", "jobs"},
		Summary:       "Empty the newsroom database, then sync the corpus into it",
		Description:   "The \"Init OLTP\" button. The lakehouse is not reset: it sees the deletes and new drafts as changes. Checks the token with article-service, then starts a job: POST /admin/reset on article-service (needs ALLOW_RESET=true there; the job fails with its 403 otherwise), then the same work as Sync OLTP. 409 while another job runs.",
		DefaultStatus: http.StatusAccepted,
		Security:      []map[string][]string{{bearerAuth: {}}},
		Errors:        []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusBadGateway},
	}, s.InitOLTP)
	huma.Register(api, huma.Operation{
		OperationID: "initLakehouse", Method: http.MethodPost, Path: "/simulator/lakehouse/init", Tags: []string{"lakehouse", "jobs"},
		Summary:       "Reset the lakehouse through the Airflow DAG lakehouse_init",
		Description:   "The \"Init lakehouse\" button. Checks the token with article-service, then starts a job that triggers the manual DAG lakehouse_init and follows it: pause newsroom_cdc_hourly, delete its runs, drop and create the slot lake_cdc, delete raw/newsroom, staging, clean and features in the bucket lake, unpause (the DAG then catches up from its start_date with a new snapshot). The job fails when ALLOW_RESET is not true or AIRFLOW_ADMIN_PASSWORD is unset. 409 while another job runs.",
		DefaultStatus: http.StatusAccepted,
		Security:      []map[string][]string{{bearerAuth: {}}},
		Errors:        []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusBadGateway},
	}, s.InitLakehouse)
	huma.Register(api, huma.Operation{
		OperationID: "lakehouseStatus", Method: http.MethodGet, Path: "/simulator/lakehouse/status", Tags: []string{"lakehouse"},
		Summary:     "The hourly CDC DAG as Airflow reports it",
		Description: "Open, no token: whether newsroom_cdc_hourly is paused, its latest run and the number of runs. 502 when Airflow does not answer.",
		Errors:      []int{http.StatusBadGateway},
	}, s.Lakehouse)
	huma.Register(api, huma.Operation{
		OperationID: "currentJob", Method: http.MethodGet, Path: "/simulator/jobs/current", Tags: []string{"jobs"},
		Summary:     "The latest job and its progress",
		Description: "Open, no token: it holds counts only. 404 when no job ran since the service started.",
		Errors:      []int{http.StatusNotFound},
	}, s.CurrentJob)
}

// Health answers ok with the number of complete corpus days.
func (s *Server) Health(ctx context.Context, _ *struct{}) (*HealthOutput, error) {
	days, err := s.backend.CorpusDays()
	if err != nil {
		return nil, huma.Error503ServiceUnavailable("corpus unreadable: " + err.Error())
	}
	out := &HealthOutput{}
	out.Body.Status, out.Body.CorpusDays = "ok", days
	return out, nil
}

// PublishAll checks the caller's token and starts the publish job with it.
func (s *Server) PublishAll(ctx context.Context, in *AuthInput) (*JobOutput, error) {
	token, err := s.authorize(ctx, in.Authorization)
	if err != nil {
		return nil, err
	}
	return s.start("publish", s.backend.PublishAll(token))
}

// Status returns the corpus status.
func (s *Server) Status(ctx context.Context, _ *struct{}) (*StatusOutput, error) {
	status, err := s.backend.Status()
	if err != nil {
		return nil, huma.Error503ServiceUnavailable("corpus unreadable: " + err.Error())
	}
	return &StatusOutput{Body: status}, nil
}

// UpdateCorpus checks the caller's token and starts the corpus update job.
func (s *Server) UpdateCorpus(ctx context.Context, in *AuthInput) (*JobOutput, error) {
	if _, err := s.authorize(ctx, in.Authorization); err != nil {
		return nil, err
	}
	return s.start("update-corpus", s.backend.UpdateCorpus())
}

// SyncOLTP checks the caller's token and starts the sync job with it.
func (s *Server) SyncOLTP(ctx context.Context, in *AuthInput) (*JobOutput, error) {
	token, err := s.authorize(ctx, in.Authorization)
	if err != nil {
		return nil, err
	}
	return s.start("sync-oltp", s.backend.SyncOLTP(token))
}

// InitOLTP checks the caller's token and starts the init-oltp job with it.
func (s *Server) InitOLTP(ctx context.Context, in *AuthInput) (*JobOutput, error) {
	token, err := s.authorize(ctx, in.Authorization)
	if err != nil {
		return nil, err
	}
	return s.start("init-oltp", s.backend.InitOLTP(token))
}

// InitLakehouse checks the caller's token and starts the init-lakehouse job.
func (s *Server) InitLakehouse(ctx context.Context, in *AuthInput) (*JobOutput, error) {
	if _, err := s.authorize(ctx, in.Authorization); err != nil {
		return nil, err
	}
	return s.start("init-lakehouse", s.backend.InitLakehouse())
}

// Lakehouse returns the lakehouse line, or 502 when Airflow does not answer.
func (s *Server) Lakehouse(ctx context.Context, _ *struct{}) (*LakehouseOutput, error) {
	view, err := s.backend.Lakehouse(ctx)
	if err != nil {
		return nil, huma.Error502BadGateway(err.Error())
	}
	return &LakehouseOutput{Body: view}, nil
}

// start runs task as a job of kind and maps a busy runner to 409.
func (s *Server) start(kind string, task jobs.Task) (*JobOutput, error) {
	view, err := s.jobs.Start(kind, task)
	if errors.Is(err, jobs.ErrBusy) {
		return nil, huma.Error409Conflict(err.Error())
	}
	return &JobOutput{Body: view}, err
}

// CurrentJob returns the latest job, or 404.
func (s *Server) CurrentJob(ctx context.Context, _ *struct{}) (*JobOutput, error) {
	view, ok := s.jobs.Current()
	if !ok {
		return nil, huma.Error404NotFound("no job has run since the service started")
	}
	return &JobOutput{Body: view}, nil
}

// authorize takes the Authorization header and returns its bearer token once article-service
// accepted it; the answer of article-service becomes 401, 403 or 502.
func (s *Server) authorize(ctx context.Context, header string) (string, error) {
	scheme, token, _ := strings.Cut(header, " ")
	token = strings.TrimSpace(token)
	if !strings.EqualFold(scheme, "bearer") || token == "" {
		return "", huma.Error401Unauthorized("missing bearer token: log in on newsroom-web first")
	}
	err := s.backend.Authorize(ctx, token)
	switch articleapi.StatusOf(err) {
	case 0:
		if err != nil {
			return "", huma.Error502BadGateway(err.Error())
		}
		return token, nil
	case http.StatusUnauthorized:
		return "", huma.Error401Unauthorized("article-service rejected the token: log in again")
	case http.StatusForbidden:
		return "", huma.Error403Forbidden("this user may not run the simulator")
	default:
		return "", huma.Error502BadGateway(err.Error())
	}
}
