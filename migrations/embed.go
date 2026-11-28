// Package migrations embeds the SQL migration files, one directory per backend.
// Nothing checks the files, so a released one must never change: an edit would
// reach new databases only.
package migrations

import "embed"

// FS holds sqlite/*.sql and postgres/*.sql.
//
//go:embed sqlite/*.sql postgres/*.sql
var FS embed.FS
