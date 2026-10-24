package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// TestParseOptions accepts the documented forms and rejects the rest.
func TestParseOptions(t *testing.T) {
	good := map[string][]string{
		"load":    {"-from", "2026-07-01", "-to", "2026-07-02", "-limit", "5"},
		"publish": {"-limit", "10"},
	}
	for command, args := range good {
		if _, err := parseOptions(command, args); err != nil {
			t.Errorf("%s %v: %v", command, args, err)
		}
	}
	if o, err := parseOptions("load", []string{"-from", "2026-07-01"}); err != nil || o.to != "2026-07-01" {
		t.Errorf("-to does not default to -from: %+v %v", o, err)
	}
	if o, err := parseOptions("load", []string{"-all"}); err != nil || !o.all {
		t.Errorf("-all: %+v %v", o, err)
	}
	bad := [][]string{
		{"load"},
		{"load", "-from", "2026-07-01", "-all"},
		{"load", "-to", "2026-07-02", "-all"},
		{"load", "-from", "2026-07-02", "-to", "2026-07-01"},
		{"load", "-from", "July"},
		{"load", "-from", "2026-07-01", "-limit", "-1"},
		{"publish", "-from", "2026-07-01"},
		{"publish", "extra"},
	}
	for _, args := range bad {
		if _, err := parseOptions(args[0], args[1:]); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

// TestParseCorpus: -to defaults to yesterday in UTC; today, a reversed range, -to without -from, a
// zero budget and a bad date are refused; no -from means every missing day.
func TestParseCorpus(t *testing.T) {
	today := time.Date(2026, 11, 28, 23, 30, 0, 0, time.UTC)
	o, err := parseCorpus([]string{"-from", "2026-11-01"}, today)
	if err != nil || o.to.Format(time.DateOnly) != "2026-11-27" || o.maxCalls != 300 {
		t.Fatalf("%+v %v", o, err)
	}
	if o, err := parseCorpus(nil, today); err != nil || !o.from.IsZero() {
		t.Fatalf("update mode: %+v %v", o, err)
	}
	bad := [][]string{
		{"-from", "2026-11-01", "-to", "2026-11-28"},
		{"-from", "2026-11-05", "-to", "2026-11-01"},
		{"-to", "2026-11-01"},
		{"-max-calls", "0"},
		{"-from", "November"},
	}
	for _, args := range bad {
		if _, err := parseCorpus(args, today); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

// TestRunNeedsThePasswordAndAKnownCommand: load without ADMIN_PASSWORD, corpus without
// GUARDIAN_API_KEY and an unknown command exit with 1 and say why on stderr, before any call.
func TestRunNeedsThePasswordAndAKnownCommand(t *testing.T) {
	env := func(string) string { return "" }
	for args, want := range map[string]string{"load -all": "ADMIN_PASSWORD", "corpus": "GUARDIAN_API_KEY", "replay": "unknown command"} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), strings.Fields(args), env, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%s: code %d, stderr %q", args, code, stderr.String())
		}
	}
}
