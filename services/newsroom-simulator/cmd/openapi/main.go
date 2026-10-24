// Command openapi prints the OpenAPI document of newsroom-simulator, generated from internal/api.
//
// Usage: go run ./cmd/openapi > api/openapi.yaml (make openapi). make lint fails if the committed
// file differs from this output.
package main

import (
	"fmt"
	"os"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/api"
)

// main writes the YAML document to stdout and exits with status 1 on error.
func main() {
	spec, err := api.Spec()
	if err != nil {
		fmt.Fprintln(os.Stderr, "openapi:", err)
		os.Exit(1)
	}
	os.Stdout.Write(spec)
}
