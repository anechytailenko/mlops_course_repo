package classifier

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// input is the request every test sends.
var input = Input{ArticleID: "environment/2026/oct/02/heatwave", Headline: "Heatwave closes schools", Body: "Text", AuthorID: "profile/jane-doe",
	RequestedAt: time.Date(2026, 10, 23, 10, 15, 0, 0, time.UTC)}

// server starts a test classifier-service whose handler is h; returns a client with the given timeout.
func server(t *testing.T, timeout time.Duration, h http.HandlerFunc) *HTTP {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewHTTP(srv.URL+"/", "secret", timeout)
}

// answer writes body as JSON with status 200.
func answer(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

// TestClassifySendsRequestAndParsesResult checks the method, path, token, request body and parsed
// response; an unknown response field is ignored.
func TestClassifySendsRequestAndParsesResult(t *testing.T) {
	var got Input
	c := server(t, DefaultTimeout, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/classify" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("request %s %s, auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		answer(w, `{"top_section":"environment","scores":{"environment":0.71,"politics":0.18},
			"top3":["environment","politics","science"],"model_version":"7","fallback_used":false,"latency_ms":12}`)
	})
	result, err := c.Classify(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if got != input {
		t.Errorf("server got %+v", got)
	}
	if result.TopSection != "environment" || result.ModelVersion != "7" || result.Scores["politics"] != 0.18 || len(result.Top3) != 3 {
		t.Fatalf("result %+v", result)
	}
}

// TestFailuresAreUnavailable checks every way the call can fail: each returns ErrUnavailable.
func TestFailuresAreUnavailable(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"server error", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }},
		{"not json", func(w http.ResponseWriter, _ *http.Request) { answer(w, "<html>") }},
		{"unknown section", func(w http.ResponseWriter, _ *http.Request) {
			answer(w, `{"top_section":"weather","model_version":"7"}`)
		}},
		{"no model version", func(w http.ResponseWriter, _ *http.Request) { answer(w, `{"top_section":"politics"}`) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := server(t, DefaultTimeout, c.handler).Classify(context.Background(), input); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("got %v, want ErrUnavailable", err)
			}
		})
	}
}

// TestSlowServerTimesOut checks the caller timeout: a server slower than it fails fast.
func TestSlowServerTimesOut(t *testing.T) {
	c := server(t, 50*time.Millisecond, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
	})
	start := time.Now()
	_, err := c.Classify(context.Background(), input)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("took %v, want about 50ms", elapsed)
	}
}

// TestUnreachableServerIsUnavailable checks a connection error (nothing listens on the address).
func TestUnreachableServerIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	if _, err := NewHTTP(srv.URL, "", DefaultTimeout).Classify(context.Background(), input); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
}

// TestNoTokenSendsNoAuthorization checks that an empty token sends no Authorization header.
func TestNoTokenSendsNoAuthorization(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Errorf("Authorization %q", auth)
		}
		answer(w, `{"top_section":"politics","model_version":"1"}`)
	}))
	t.Cleanup(srv.Close)
	if _, err := NewHTTP(srv.URL, "", DefaultTimeout).Classify(context.Background(), input); err != nil {
		t.Fatal(err)
	}
}

// TestFakeRecordsCalls checks the test double used by the service layer.
func TestFakeRecordsCalls(t *testing.T) {
	var c Classifier = &Fake{Err: ErrUnavailable}
	if _, err := c.Classify(context.Background(), input); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	if calls := c.(*Fake).Calls; len(calls) != 1 || calls[0].ArticleID != "environment/2026/oct/02/heatwave" {
		t.Fatalf("calls %+v", calls)
	}
}
