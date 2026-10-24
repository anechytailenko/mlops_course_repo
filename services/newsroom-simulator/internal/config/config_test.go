package config

import (
	"strings"
	"testing"
)

// TestDefaultsAndHiddenPassword: without variables the local defaults apply; the password is
// required only when asked for and never appears in String.
func TestDefaultsAndHiddenPassword(t *testing.T) {
	s := FromEnv(func(string) string { return "" })
	if s.NewsroomURL != DefaultNewsroomURL || s.CorpusRoot != DefaultCorpusRoot || s.Addr != DefaultAddr || s.AdminUser != "admin" {
		t.Fatalf("%+v", s)
	}
	if _, err := s.AdminPassword(); err == nil || !strings.Contains(err.Error(), "ADMIN_PASSWORD") {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.GuardianKey(); err == nil || !strings.Contains(err.Error(), "GUARDIAN_API_KEY") {
		t.Fatalf("err = %v", err)
	}
	env := map[string]string{"ADMIN_PASSWORD": "s3cret", "NEWSROOM_URL": "http://article-service:8080", "GUARDIAN_API_KEY": "k3y"}
	s = FromEnv(func(name string) string { return env[name] })
	key, _ := s.GuardianKey()
	if p, _ := s.AdminPassword(); p != "s3cret" || key != "k3y" || s.NewsroomURL != env["NEWSROOM_URL"] || strings.Contains(s.String(), "s3cret") || strings.Contains(s.String(), "k3y") {
		t.Fatalf("%s", s)
	}
}

// TestAirflowSettings: the Airflow password is required only when asked for, is not in String, and
// ALLOW_RESET is on only for "true".
func TestAirflowSettings(t *testing.T) {
	s := FromEnv(func(string) string { return "" })
	if _, err := s.AirflowPassword(); err == nil || s.AirflowURL != DefaultAirflowURL || s.AllowReset {
		t.Fatalf("%v %+v", err, s)
	}
	env := map[string]string{"AIRFLOW_ADMIN_PASSWORD": "a1rflow", "ALLOW_RESET": "true", "AIRFLOW_URL": "http://airflow-apiserver:8080"}
	s = FromEnv(func(name string) string { return env[name] })
	if p, _ := s.AirflowPassword(); p != "a1rflow" || !s.AllowReset || strings.Contains(s.String(), "a1rflow") {
		t.Fatalf("%s", s)
	}
	if FromEnv(func(name string) string { return map[string]string{"ALLOW_RESET": "yes"}[name] }).AllowReset {
		t.Fatal("only true turns reset on")
	}
}
