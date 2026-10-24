package guardian

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// day is the UTC day the fixture page was asked for.
var day = time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC)

// edited returns the fixture page after change has edited its decoded response.
func edited(t *testing.T, change func(response map[string]any)) []byte {
	t.Helper()
	var page map[string]any
	if err := json.Unmarshal(fixture(t, "search.json"), &page); err != nil {
		t.Fatal(err)
	}
	change(page["response"].(map[string]any))
	data, _ := json.Marshal(page)
	return data
}

// first returns the first article of a decoded response.
func first(r map[string]any) map[string]any {
	return r["results"].([]any)[0].(map[string]any)
}

// TestRecordedPageMatchesTheContract: the saved page used by the tests is valid for its day.
func TestRecordedPageMatchesTheContract(t *testing.T) {
	if problems := CheckPage(fixture(t, "search.json"), day); len(problems) > 0 {
		t.Fatal(problems)
	}
}

// TestDriftIsReported: a removed field, a new content type, a changed type, a tag without type and a
// changed time format each give a readable problem.
func TestDriftIsReported(t *testing.T) {
	cases := map[string]func(map[string]any){
		"fields.bodyText is missing":        func(r map[string]any) { delete(first(r)["fields"].(map[string]any), "bodyText") },
		`expected "article"`:                func(r map[string]any) { first(r)["type"] = "liveblog" },
		"total is string, expected integer": func(r map[string]any) { r["total"] = "270" },
		"lacks id or type":                  func(r map[string]any) { first(r)["tags"] = []any{map[string]any{"id": "profile/x"}} },
		"not an ISO 8601 UTC timestamp":     func(r map[string]any) { first(r)["webPublicationDate"] = "2026-10-22T23:51:24+01:00" },
	}
	for want, change := range cases {
		problems := CheckPage(edited(t, change), time.Time{})
		if !strings.Contains(strings.Join(problems, "\n"), want) {
			t.Errorf("want %q in %v", want, problems)
		}
	}
}

// TestStatusErrorIsReportedAlone: an error envelope is one problem, not a cascade.
func TestStatusErrorIsReportedAlone(t *testing.T) {
	problems := CheckPage(edited(t, func(r map[string]any) { r["status"] = "error" }), time.Time{})
	if len(problems) != 1 || problems[0] != `response.status is "error", expected "ok"` {
		t.Fatal(problems)
	}
}

// TestArticleOutsideTheDayIsReported: lastModified must fall inside the asked UTC day.
func TestArticleOutsideTheDayIsReported(t *testing.T) {
	problems := CheckPage(fixture(t, "search.json"), day.AddDate(0, 0, 1))
	if len(problems) != 3 || !strings.Contains(problems[0], "outside 2026-10-24") {
		t.Fatal(problems)
	}
}

// TestUsualFieldsAreCheckedByShareOnLargePages: 30 articles without a standfirst trip the share rule;
// 3 do not.
func TestUsualFieldsAreCheckedByShareOnLargePages(t *testing.T) {
	without := func(n int) func(map[string]any) {
		return func(r map[string]any) {
			a := first(r)
			delete(a["fields"].(map[string]any), "standfirst")
			results := make([]any, n)
			for i := range results {
				results[i] = a
			}
			r["results"] = results
		}
	}
	if problems := CheckPage(edited(t, without(30)), day); !strings.Contains(strings.Join(problems, "\n"), "standfirst on 0%") {
		t.Fatal(problems)
	}
	if problems := CheckPage(edited(t, without(3)), day); len(problems) > 0 {
		t.Fatal(problems)
	}
}
