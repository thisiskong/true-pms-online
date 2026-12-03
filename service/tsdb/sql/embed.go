// Package sqlfiles embeds the ClickHouse DDL (sql/*.sql) that `tsdb migrate` applies.
package sqlfiles

import "embed"

//go:embed *.sql
var FS embed.FS
