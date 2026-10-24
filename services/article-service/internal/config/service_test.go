package config

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	secret   = "0123456789abcdef0123456789abcdef"
	writerPw = "writer-password-value"
	adminPw  = "admin-password-value"
)

// base returns the variables every service needs, plus extra.
func base(extra map[string]string) map[string]string {
	values := map[string]string{"JWT_SECRET": secret, "WRITER_PASSWORD": writerPw}
	for k, v := range extra {
		values[k] = v
	}
	return values
}

// TestServiceDefaults checks the address and token lifetime used when only the secrets are set.
func TestServiceDefaults(t *testing.T) {
	s, err := ServiceFromEnv(env(base(nil)))
	if err != nil {
		t.Fatal(err)
	}
	if s.Addr != ":8080" || s.TokenTTL != 12*time.Hour || s.Secret() != secret || s.WriterPassword() != writerPw || s.Classifier.URL != "" {
		t.Fatalf("got %s", s)
	}
}

// TestServiceOverrides checks that HTTP_ADDR, JWT_TTL and the classifier settings replace the defaults.
func TestServiceOverrides(t *testing.T) {
	s, err := ServiceFromEnv(env(base(map[string]string{"HTTP_ADDR": ":9090", "JWT_TTL": "30m",
		"CLASSIFIER_URL": "http://classifier-service:8000", "CLASSIFIER_TOKEN": "tok"})))
	if err != nil {
		t.Fatal(err)
	}
	if s.Addr != ":9090" || s.TokenTTL != 30*time.Minute || s.Classifier.URL != "http://classifier-service:8000" || s.Classifier.Token() != "tok" {
		t.Fatalf("got %s", s)
	}
}

// TestServiceRejectsBadValues checks a missing secret or writer password and a bad TTL.
func TestServiceRejectsBadValues(t *testing.T) {
	cases := map[string]map[string]string{
		"no secret":          {"WRITER_PASSWORD": writerPw},
		"no writer password": {"JWT_SECRET": secret},
		"ttl not time":       base(map[string]string{"JWT_TTL": "soon"}),
		"ttl zero":           base(map[string]string{"JWT_TTL": "0s"}),
	}
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ServiceFromEnv(env(values)); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

// TestWorkerSettings checks the defaults of suggestion-worker and their overrides and limits.
func TestWorkerSettings(t *testing.T) {
	w, err := WorkerFromEnv(env(nil))
	if err != nil || w.Interval != 5*time.Second || w.Batch != 20 {
		t.Fatalf("defaults %+v, %v", w, err)
	}
	w, err = WorkerFromEnv(env(map[string]string{"WORKER_INTERVAL": "1s", "WORKER_BATCH": "50"}))
	if err != nil || w.Interval != time.Second || w.Batch != 50 {
		t.Fatalf("overrides %+v, %v", w, err)
	}
	for _, bad := range []map[string]string{{"WORKER_INTERVAL": "0s"}, {"WORKER_BATCH": "0"}, {"WORKER_BATCH": "many"}} {
		if _, err := WorkerFromEnv(env(bad)); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// TestSeedNeedsBothPasswords checks that the seed job refuses to run without either password.
func TestSeedNeedsBothPasswords(t *testing.T) {
	s, err := SeedFromEnv(env(map[string]string{"ADMIN_PASSWORD": adminPw, "WRITER_PASSWORD": writerPw}))
	if err != nil || s.AdminPassword() != adminPw || s.WriterPassword() != writerPw {
		t.Fatalf("%v", err)
	}
	if _, err := SeedFromEnv(env(map[string]string{"ADMIN_PASSWORD": adminPw})); err == nil || !strings.Contains(err.Error(), "WRITER_PASSWORD") {
		t.Fatalf("error %v", err)
	}
}

// TestSettingsNeverPrintSecrets checks every formatting verb that could leak a secret or password.
func TestSettingsNeverPrintSecrets(t *testing.T) {
	s, _ := ServiceFromEnv(env(base(map[string]string{"CLASSIFIER_TOKEN": "classifier-token-value", "CLASSIFIER_URL": "http://c"})))
	sd, _ := SeedFromEnv(env(map[string]string{"ADMIN_PASSWORD": adminPw, "WRITER_PASSWORD": writerPw}))
	w, _ := WorkerFromEnv(env(map[string]string{"CLASSIFIER_TOKEN": "classifier-token-value"}))
	for _, value := range []any{s, sd, w} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			out := fmt.Sprintf(verb, value)
			for _, secretValue := range []string{secret, writerPw, adminPw, "classifier-token-value"} {
				if strings.Contains(out, secretValue) {
					t.Fatalf("%s printed a secret: %s", verb, out)
				}
			}
		}
	}
}

// TestResetIsOnOnlyForExactlyTrue: unset, "1" and "TRUE" keep the reset off; "true" turns it on.
func TestResetIsOnOnlyForExactlyTrue(t *testing.T) {
	for value, want := range map[string]bool{"": false, "1": false, "TRUE": false, "true": true} {
		env := map[string]string{"JWT_SECRET": "x", "WRITER_PASSWORD": "y", "ALLOW_RESET": value}
		s, err := ServiceFromEnv(func(k string) string { return env[k] })
		if err != nil || s.AllowReset != want || !strings.Contains(s.String(), fmt.Sprintf("allow_reset=%t", want)) {
			t.Fatalf("%q: %+v %v", value, s.AllowReset, err)
		}
	}
}
