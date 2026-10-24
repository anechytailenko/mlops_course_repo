// Package migrations embeds the SQL migrations of the newsroom database (design 5.2),
// so the migrate command and the tests carry them inside the binary.
package migrations

import "embed"

// FS holds every NNNNN_name.sql file of this directory, in goose format.
//
//go:embed *.sql
var FS embed.FS
