// Package migrations embeds the NotifyKit v2 SQL migrations for its own
// central database. They are applied by `notifykit migrate` and tracked in
// notifykit_schema_migrations.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
