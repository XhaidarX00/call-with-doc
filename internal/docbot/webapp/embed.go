package webapp

import "embed"

// StaticFS embeds the Telegram Mini App frontend assets into the Go binary.
//
//go:embed static/*
var StaticFS embed.FS
