// Package config reads the settings of newsroom-simulator from the environment (design 6.2, 6.4). The
// admin password and the Guardian key are unexported and never printed.
package config

import (
	"errors"
	"fmt"
)

// Defaults for running from the repository root.
const (
	DefaultNewsroomURL = "http://localhost:8080"
	DefaultCorpusRoot  = "data/external/guardian"
	DefaultSectionMap  = "configs/section_map.yaml"
	DefaultAddr        = ":8000"
	DefaultAdminUser   = "admin"
	DefaultGuardianURL = "https://content.guardianapis.com"
	DefaultAirflowURL  = "http://localhost:8083"
)

// Settings of the simulator: where article-service, the corpus and the section map are, the listen
// address of the server, and the admin credentials of the command line.
type Settings struct {
	NewsroomURL string
	CorpusRoot  string
	SectionMap  string
	Addr        string
	AdminUser   string
	GuardianURL string
	DVCRepo     string
	AirflowURL  string
	AirflowUser string
	AllowReset  bool
	password    string
	guardianKey string
	airflowPass string
}

// FromEnv reads NEWSROOM_URL, CORPUS_ROOT, SECTION_MAP, SIMULATOR_ADDR, ADMIN_USER, ADMIN_PASSWORD,
// GUARDIAN_API_URL, GUARDIAN_API_KEY, DVC_REPO, AIRFLOW_URL, AIRFLOW_ADMIN_USER, AIRFLOW_ADMIN_PASSWORD
// and ALLOW_RESET through getenv, with defaults for all but the three secrets and DVC_REPO (unset: the
// server does not run DVC). ALLOW_RESET is true only when it is "true".
func FromEnv(getenv func(string) string) Settings {
	value := func(name, fallback string) string {
		if v := getenv(name); v != "" {
			return v
		}
		return fallback
	}
	return Settings{
		NewsroomURL: value("NEWSROOM_URL", DefaultNewsroomURL),
		CorpusRoot:  value("CORPUS_ROOT", DefaultCorpusRoot),
		SectionMap:  value("SECTION_MAP", DefaultSectionMap),
		Addr:        value("SIMULATOR_ADDR", DefaultAddr),
		AdminUser:   value("ADMIN_USER", DefaultAdminUser),
		GuardianURL: value("GUARDIAN_API_URL", DefaultGuardianURL),
		DVCRepo:     getenv("DVC_REPO"),
		AirflowURL:  value("AIRFLOW_URL", DefaultAirflowURL),
		AirflowUser: value("AIRFLOW_ADMIN_USER", DefaultAdminUser),
		AllowReset:  getenv("ALLOW_RESET") == "true",
		password:    getenv("ADMIN_PASSWORD"),
		guardianKey: getenv("GUARDIAN_API_KEY"),
		airflowPass: getenv("AIRFLOW_ADMIN_PASSWORD"),
	}
}

// AdminPassword returns ADMIN_PASSWORD, or an error naming the variable when it is unset; only the
// command line needs it, the server acts with the caller's token.
func (s Settings) AdminPassword() (string, error) {
	if s.password == "" {
		return "", errors.New("ADMIN_PASSWORD is not set (see .env.example)")
	}
	return s.password, nil
}

// GuardianKey returns GUARDIAN_API_KEY, or an error naming the variable when it is unset; only the
// corpus download needs it.
func (s Settings) GuardianKey() (string, error) {
	if s.guardianKey == "" {
		return "", errors.New("GUARDIAN_API_KEY is not set (see .env.example)")
	}
	return s.guardianKey, nil
}

// AirflowPassword returns AIRFLOW_ADMIN_PASSWORD, or an error naming the variable when it is unset;
// only the lakehouse line and Init lakehouse need it.
func (s Settings) AirflowPassword() (string, error) {
	if s.airflowPass == "" {
		return "", errors.New("AIRFLOW_ADMIN_PASSWORD is not set for newsroom-simulator (see .env.example)")
	}
	return s.airflowPass, nil
}

// String describes the settings without the passwords and the key.
func (s Settings) String() string {
	return fmt.Sprintf("newsroom=%s corpus=%s sections=%s addr=%s admin=%s dvc_repo=%q guardian_key_set=%t airflow=%s allow_reset=%t",
		s.NewsroomURL, s.CorpusRoot, s.SectionMap, s.Addr, s.AdminUser, s.DVCRepo, s.guardianKey != "", s.AirflowURL, s.AllowReset)
}
