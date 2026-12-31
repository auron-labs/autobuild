package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

const watchInterval = time.Second

// watchStatus redraws the status in place every watchInterval until ctx is
// cancelled or the daemon cannot be reached.
func watchStatus(ctx context.Context, w io.Writer, socket string, limit int) error {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	// The first frame clears the whole screen; later ones overwrite it, which
	// keeps repeated frames out of the scrollback.
	clearScreen := "\x1b[H\x1b[2J"
	var frame bytes.Buffer
	for {
		resp, err := send(ctx, socket, Request{Status: true})
		if err != nil {
			return err
		}
		frame.Reset()
		frame.WriteString(clearScreen)
		if err := printStatus(&frame, resp, limit); err != nil {
			return err
		}
		// A single write avoids flicker.
		if _, err := w.Write(frame.Bytes()); err != nil {
			return fmt.Errorf("writing status: %w", err)
		}
		clearScreen = "\x1b[H\x1b[J"

		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// printStatus writes the builds in progress followed by up to limit finished
// runs.
func printStatus(w io.Writer, resp Response, limit int) error {
	var running, finished []Run
	for _, r := range resp.Runs {
		if r.Result == resultRunning {
			running = append(running, r)
		} else if len(finished) < limit {
			finished = append(finished, r)
		}
	}

	if len(running) == 0 {
		fmt.Fprintln(w, "Idle.")
	} else {
		fmt.Fprintln(w, "Building:")
	}
	for _, r := range running {
		queued := ""
		if slices.Contains(resp.Queued, r.Project) {
			queued = ", rebuild queued"
		}
		fmt.Fprintf(w, "  %s  run %d, %s, %s, %s%s\n", r.Project, r.ID, shortCommit(r.Commit), r.Trigger,
			time.Since(r.Started).Round(time.Second), queued)
		if r.Stage != "" {
			fmt.Fprintf(w, "    %s: %s\n", r.Stage, firstLine(r.Command))
		}
		if r.Log != "" {
			fmt.Fprintf(w, "    log: %s\n", r.Log)
		}
	}

	if len(finished) == 0 {
		return nil
	}
	fmt.Fprintln(w, "\nRecent runs:")
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "ID\tPROJECT\tRESULT\tCOMMIT\tTRIGGER\tSTARTED\tDURATION\tFAILED STEP")
	logDir := ""
	for _, r := range finished {
		duration := "-"
		if !r.Finished.IsZero() {
			duration = r.Finished.Sub(r.Started).Round(time.Millisecond).String()
		}
		failure := ""
		if r.Result == resultFailed {
			failure = fmt.Sprintf("%s: %s (%s)", r.Stage, firstLine(r.Command), r.Error)
		}
		fmt.Fprintf(table, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Project, r.Result, shortCommit(r.Commit),
			r.Trigger, r.Started.Local().Format("Jan 02 15:04:05"), duration, failure)
		if r.Log != "" {
			logDir = filepath.Dir(r.Log)
		}
	}
	if err := table.Flush(); err != nil {
		return fmt.Errorf("writing status: %w", err)
	}
	if logDir != "" {
		fmt.Fprintf(w, "\nFull output: %s\n", filepath.Join(logDir, "<ID>.log"))
	}
	return nil
}

func shortCommit(commit string) string {
	return cmp.Or(commit[:min(len(commit), 7)], "-")
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
