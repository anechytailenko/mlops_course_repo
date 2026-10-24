// Package airflow is a small client of the Airflow 3 REST API (design 6.2, 6.3): log in, unpause and
// trigger a DAG, follow one run, read the latest run. newsroom-simulator uses it for the button
// Init lakehouse (plan 5.9), which runs the DAG lakehouse_init, and for the lakehouse line of the
// admin panel. The password is sent only to /auth/token and never logged or put in an error.
package airflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Run is one DAG run as the API reports it.
type Run struct {
	DagID            string `json:"dag_id"`
	RunID            string `json:"dag_run_id"`
	State            string `json:"state"`
	DataIntervalEnd  string `json:"data_interval_end,omitempty"`
	DataIntervalFrom string `json:"data_interval_start,omitempty"`
}

// Finished reports whether the run ended, in success or failure.
func (r Run) Finished() bool {
	return r.State == "success" || r.State == "failed"
}

// Client talks to one Airflow api-server as one user.
type Client struct {
	base     string
	user     string
	password string
	http     *http.Client
}

// New returns a client of the api-server at base (http://airflow-apiserver:8080) as user.
func New(base, user, password string, h *http.Client) *Client {
	return &Client{base: strings.TrimRight(base, "/"), user: user, password: password, http: h}
}

// Session is a logged-in client.
type Session struct {
	c     *Client
	token string
}

// Login exchanges the password for a bearer token.
func (c *Client) Login(ctx context.Context) (*Session, error) {
	var answer struct {
		AccessToken string `json:"access_token"`
	}
	s := &Session{c: c}
	if err := s.call(ctx, http.MethodPost, "/auth/token", map[string]string{"username": c.user, "password": c.password}, &answer); err != nil {
		return nil, err
	}
	s.token = answer.AccessToken
	return s, nil
}

// Unpause unpauses dagID (new DAGs start paused, and a run of a paused DAG stays queued).
func (s *Session) Unpause(ctx context.Context, dagID string) error {
	return s.call(ctx, http.MethodPatch, "/api/v2/dags/"+url.PathEscape(dagID), map[string]bool{"is_paused": false}, nil)
}

// Paused reports whether dagID is paused.
func (s *Session) Paused(ctx context.Context, dagID string) (bool, error) {
	var answer struct {
		IsPaused bool `json:"is_paused"`
	}
	err := s.call(ctx, http.MethodGet, "/api/v2/dags/"+url.PathEscape(dagID), nil, &answer)
	return answer.IsPaused, err
}

// Trigger starts a manual run of dagID without a logical date and returns it.
func (s *Session) Trigger(ctx context.Context, dagID string) (Run, error) {
	var run Run
	err := s.call(ctx, http.MethodPost, "/api/v2/dags/"+url.PathEscape(dagID)+"/dagRuns", map[string]any{"logical_date": nil, "conf": map[string]any{}}, &run)
	return run, err
}

// Get returns the current state of one run.
func (s *Session) Get(ctx context.Context, dagID, runID string) (Run, error) {
	var run Run
	err := s.call(ctx, http.MethodGet, "/api/v2/dags/"+url.PathEscape(dagID)+"/dagRuns/"+url.PathEscape(runID), nil, &run)
	return run, err
}

// Latest returns the run of dagID that ran last (by run_after: manual runs have no logical date)
// and the number of runs, or ok false when it has none.
func (s *Session) Latest(ctx context.Context, dagID string) (run Run, total int, ok bool, err error) {
	var answer struct {
		Runs  []Run `json:"dag_runs"`
		Total int   `json:"total_entries"`
	}
	if err = s.call(ctx, http.MethodGet, "/api/v2/dags/"+url.PathEscape(dagID)+"/dagRuns?order_by=-run_after&limit=1", nil, &answer); err != nil || len(answer.Runs) == 0 {
		return Run{}, answer.Total, false, err
	}
	return answer.Runs[0], answer.Total, true, nil
}

// Wait polls the run every interval until it finishes or ctx ends.
func (s *Session) Wait(ctx context.Context, run Run, every time.Duration, progress func(Run)) (Run, error) {
	for {
		current, err := s.Get(ctx, run.DagID, run.RunID)
		if err != nil {
			return current, err
		}
		progress(current)
		if current.Finished() {
			return current, nil
		}
		select {
		case <-ctx.Done():
			return current, ctx.Err()
		case <-time.After(every):
		}
	}
}

// call sends one JSON request and decodes the answer into out (unless nil); a status of 400 or more
// becomes an error with the status and the problem detail, never with the request body.
func (s *Session) call(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.c.base+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	resp, err := s.c.http.Do(req)
	if err != nil {
		return fmt.Errorf("airflow %s %s: %w", method, strings.SplitN(path, "?", 2)[0], err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var problem struct {
			Detail any `json:"detail"`
		}
		_ = json.Unmarshal(raw, &problem)
		return fmt.Errorf("airflow %s %s: %d %v", method, strings.SplitN(path, "?", 2)[0], resp.StatusCode, problem.Detail)
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}
