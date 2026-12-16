// Package protofiles embeds the .proto sources, which are registered with the
// schema registry as-is.
package protofiles

import _ "embed"

//go:embed ledger/v1/events.proto
var LedgerEventsV1 string
