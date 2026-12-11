// Package evals embeds the stored eval baseline so the dashboard can show it without a network call.
package evals

import _ "embed"

//go:embed baseline.json
var Baseline []byte
