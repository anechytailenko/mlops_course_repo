//go:build contract

package corpus

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/guardian"
)

// TestYesterdayMatchesTheContract asks for one page of yesterday's corpus query (one API call, 50
// articles) and expects no contract violations (design 7.3). Run by make contract and the scheduled
// workflow guardian-contract.yml. A missing key fails instead of skipping, so the job cannot pass
// without checking.
func TestYesterdayMatchesTheContract(t *testing.T) {
	key := os.Getenv("GUARDIAN_API_KEY")
	if key == "" {
		t.Fatal("GUARDIAN_API_KEY is not set: the contract test needs the key (GitHub secret in CI)")
	}
	base := os.Getenv("GUARDIAN_API_URL")
	if base == "" {
		base = guardian.DefaultBaseURL
	}
	client, err := guardian.NewClient(key, base, &http.Client{Timeout: 30 * time.Second}, guardian.DefaultRateLimit(), guardian.DefaultRetry())
	if err != nil {
		t.Fatal(err)
	}
	yesterday := Yesterday(time.Now())
	params := DayQuery(yesterday)
	params.Set("page-size", "50")
	params.Set("page", "1")
	page, err := client.Search(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Results) == 0 {
		t.Fatalf("no articles last modified on %s", yesterday.Format(time.DateOnly))
	}
	if problems := guardian.CheckPage(page.Raw, yesterday); len(problems) > 0 {
		t.Fatalf("Guardian API drifted from the contract:\n%v", problems[:min(20, len(problems))])
	}
}
