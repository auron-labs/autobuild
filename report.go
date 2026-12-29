package main

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/getsentry/sentry-go"
)

const sentryFlushTimeout = 2 * time.Second

// logError logs a daemon failure and reports it to Sentry when SENTRY_DSN is
// set. args are logged only: they can hold build output, which may contain
// secrets. project may be empty.
func logError(project, msg string, err error, args ...any) {
	if project != "" {
		args = append(args, "project", project)
	}
	slog.Error(msg, append(args, "err", err)...)

	hub := sentry.CurrentHub().Clone()
	if project != "" {
		hub.Scope().SetTag("project", project)
	}
	hub.CaptureException(fmt.Errorf("%s: %w", msg, err))
}

// reportPanic is deferred in each daemon goroutine to report a crash before it
// takes the process down.
func reportPanic() {
	if r := recover(); r != nil {
		sentry.CurrentHub().Clone().Recover(r)
		sentry.Flush(sentryFlushTimeout)
		panic(r)
	}
}
