package guardian

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

// The contract of one /search page (design 7.3: the API does not announce schema changes, and an
// unknown field is dropped silently). Presence rates measured on 33 865 articles, 2026-11-28.
var (
	envelopeKeys = []keyKind{{"status", "string"}, {"total", "integer"}, {"pages", "integer"}, {"currentPage", "integer"}, {"pageSize", "integer"}, {"results", "array"}}
	articleKeys  = []keyKind{{"id", "string"}, {"type", "string"}, {"sectionId", "string"}, {"webPublicationDate", "string"}, {"fields", "object"}, {"tags", "array"}}
	alwaysFields = []string{"headline", "bodyText", "lastModified"}
	usualFields  = []share{{"standfirst", 0.8}, {"firstPublicationDate", 0.8}}
)

// minResultsForShares is the page size below which the presence shares are not checked: one
// article without a standfirst would swing the share.
const minResultsForShares = 20

// keyKind is a required key and its JSON kind.
type keyKind struct {
	key, kind string
}

// share is a usual field and the least share of articles that must have it.
type share struct {
	field   string
	minimum float64
}

// CheckPage takes the body of one /search page and, unless day is zero, the UTC day it was asked
// for; it returns the contract violations, none when the page is what the corpus code expects.
func CheckPage(body []byte, day time.Time) []string {
	var page struct {
		Response map[string]any `json:"response"`
	}
	if err := json.Unmarshal(body, &page); err != nil || page.Response == nil {
		return []string{"the body is not a JSON object with a response envelope"}
	}
	response := page.Response
	if problems := typed(response, envelopeKeys, "response"); len(problems) > 0 {
		return problems
	}
	if response["status"] != "ok" {
		return []string{fmt.Sprintf("response.status is %q, expected \"ok\"", response["status"])}
	}
	results := response["results"].([]any)
	var problems []string
	for n, item := range results {
		where := fmt.Sprintf("results[%d]", n)
		article, ok := item.(map[string]any)
		if !ok {
			problems = append(problems, where+" is not an object")
			continue
		}
		problems = append(problems, checkArticle(article, where, day)...)
	}
	return append(problems, shares(results)...)
}

// checkArticle checks required keys and kinds, type article, the always-present fields, contributor
// tags with id and type, UTC ISO timestamps, and lastModified inside the asked day.
func checkArticle(article map[string]any, where string, day time.Time) []string {
	problems := typed(article, articleKeys, where)
	if len(problems) > 0 {
		return problems
	}
	if article["type"] != "article" {
		problems = append(problems, fmt.Sprintf("%s.type is %q, expected \"article\"", where, article["type"]))
	}
	fields := article["fields"].(map[string]any)
	for _, name := range alwaysFields {
		if _, ok := fields[name]; !ok {
			problems = append(problems, fmt.Sprintf("%s.fields.%s is missing", where, name))
		}
	}
	for i, t := range article["tags"].([]any) {
		tag, ok := t.(map[string]any)
		_, hasID := tag["id"]
		_, hasType := tag["type"]
		if !ok || !hasID || !hasType {
			problems = append(problems, fmt.Sprintf("%s.tags[%d] lacks id or type", where, i))
		}
	}
	stamps := [][2]any{{"webPublicationDate", article["webPublicationDate"]}}
	for _, name := range []string{"lastModified", "firstPublicationDate"} {
		if v, ok := fields[name]; ok {
			stamps = append(stamps, [2]any{"fields." + name, v})
		}
	}
	for _, s := range stamps {
		if _, ok := utc(s[1]); !ok {
			problems = append(problems, fmt.Sprintf("%s.%s is not an ISO 8601 UTC timestamp: %v", where, s[0], s[1]))
		}
	}
	if modified, ok := utc(fields["lastModified"]); ok && !day.IsZero() && modified.Format(time.DateOnly) != day.Format(time.DateOnly) {
		problems = append(problems, fmt.Sprintf("%s.fields.lastModified %v is outside %s", where, fields["lastModified"], day.Format(time.DateOnly)))
	}
	return problems
}

// shares checks that the usual fields are on most articles of a page of at least
// minResultsForShares articles.
func shares(results []any) []string {
	if len(results) < minResultsForShares {
		return nil
	}
	var problems []string
	for _, s := range usualFields {
		n := 0
		for _, item := range results {
			article, _ := item.(map[string]any)
			fields, _ := article["fields"].(map[string]any)
			if _, ok := fields[s.field]; ok {
				n++
			}
		}
		got := float64(n) / float64(len(results))
		if got < s.minimum {
			problems = append(problems, fmt.Sprintf("fields.%s on %.0f%% of articles, expected at least %.0f%%", s.field, got*100, s.minimum*100))
		}
	}
	return problems
}

// typed returns a problem for each key that is missing from data or has another JSON kind.
func typed(data map[string]any, keys []keyKind, where string) []string {
	var problems []string
	for _, k := range keys {
		value, ok := data[k.key]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s.%s is missing", where, k.key))
		} else if got := kindOf(value); got != k.kind {
			problems = append(problems, fmt.Sprintf("%s.%s is %s, expected %s", where, k.key, got, k.kind))
		}
	}
	return problems
}

// kindOf names the JSON kind of a decoded value: string, integer, number, boolean, array, object or null.
func kindOf(value any) string {
	switch v := value.(type) {
	case string:
		return "string"
	case float64:
		if v == math.Trunc(v) {
			return "integer"
		}
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return "null"
	}
}

// utc parses "2026-10-23T05:00:00Z"; anything else (another zone, no zone, not a string) is false.
func utc(value any) (time.Time, bool) {
	s, ok := value.(string)
	if !ok || !strings.HasSuffix(s, "Z") {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}
