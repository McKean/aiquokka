package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/McKean/aiquokka/internal/httpx"
	"github.com/McKean/aiquokka/internal/muse"
	"github.com/McKean/aiquokka/internal/usage"
	"gopkg.in/yaml.v3"
)

// structured reports whether a machine-readable format was requested.
func structured() bool { return jsonOut || yamlOut }

// emit writes v to stdout as JSON or YAML per the output flags.
func emit(v any) error {
	if yamlOut {
		enc := yaml.NewEncoder(os.Stdout)
		enc.SetIndent(2)
		if err := enc.Encode(v); err != nil {
			return err
		}
		return enc.Close()
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// fetchContext applies the flags that govern a fetch to its context.
func fetchContext(ctx context.Context) context.Context {
	if noRefresh {
		return usage.WithoutRefresh(ctx)
	}
	return ctx
}

// fetcher fetches a usage report for one provider.
type fetcher func(ctx context.Context) (*usage.Report, error)

// provider pairs a display name (and optional CLI aliases) with its fetcher.
type provider struct {
	name    string
	aliases []string
	fetch   fetcher
}

func (p provider) matches(name string) bool {
	if strings.EqualFold(p.name, name) {
		return true
	}
	for _, alias := range p.aliases {
		if strings.EqualFold(alias, name) {
			return true
		}
	}
	return false
}

const (
	defaultSingleTimeout    = 20 * time.Second
	defaultAggregateTimeout = 30 * time.Second
	museTimeoutHeadroom     = 5 * time.Second
)

// Allow muse serve to finish before the outer command deadline.
func commandTimeout(defaultTimeout time.Duration) time.Duration {
	if mt, ok := muse.ServeTimeoutOverride(); ok {
		return max(defaultTimeout, mt+museTimeoutHeadroom)
	}
	return defaultTimeout
}

// fetchAnsweredDeadline bounds batch/structured aggregate collection, matching
// httpx.Client.Timeout unless AIQUOKKA_MUSE_CLI_TIMEOUT asks for longer.
func fetchAnsweredDeadline() time.Duration {
	d := httpx.Client.Timeout
	if mt, ok := muse.ServeTimeoutOverride(); ok && mt > d {
		d = mt
	}
	return d
}

// run executes a single provider fetch and renders the result honoring --json.
// With --watch, it refreshes every watchInterval until interrupted.
func run(f fetcher) error {
	return maybeWatch(func(parent context.Context) error {
		ctx, cancel := context.WithTimeout(fetchContext(parent), commandTimeout(defaultSingleTimeout))
		defer cancel()

		report, err := f(ctx)
		if err != nil {
			return err
		}

		now := time.Now()
		if report.EvaluatedAt.IsZero() {
			report.EvaluatedAt = now
		}
		if structured() {
			return emit(report)
		}
		usage.Render(os.Stdout, report, now)
		return nil
	})
}

// maybeWatch runs fn once, or repeatedly every watchInterval when --watch is set.
// Ctrl+C / SIGTERM stops cleanly (exit 0). Interrupt during a fetch cancels it.
// If work is stuck outside the cancelled context (a Keychain dialog), a second
// Ctrl+C or a short grace period force-exits.
func maybeWatch(fn func(ctx context.Context) error) error {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)

	done := make(chan struct{})
	defer close(done)

	go func() {
		select {
		case <-sigs:
			stop()
			select {
			case <-sigs:
				os.Exit(130)
			case <-done:
			case <-time.After(stuckInterruptGrace):
				os.Exit(130)
			}
		case <-ctx.Done():
		}
	}()

	return watchLoop(ctx, watch, watchInterval, fn)
}

// stuckInterruptGrace is how long we wait after Ctrl+C for in-flight work to
// unwind before killing the process. Long enough for a context-aware fetch to
// return; short enough that a Keychain dialog cannot trap the terminal.
const stuckInterruptGrace = 500 * time.Millisecond

// watchLoop is the core of --watch. enabled=false runs fn once.
// ctx cancellation (e.g. Ctrl+C) ends the loop with a nil error.
// On a TTY the wait shows a pulsating countdown; press r to refresh early.
func watchLoop(ctx context.Context, enabled bool, interval time.Duration, fn func(ctx context.Context) error) error {
	if !enabled {
		return fn(ctx)
	}

	for {
		if err := fn(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		switch waitForRefresh(ctx, interval) {
		case watchStop:
			return nil
		case watchTick, watchManual:
			clearWatchFrame()
		}
	}
}

// clearWatchFrame prepares the terminal for the next --watch refresh.
func clearWatchFrame() {
	if structured() {
		return
	}
	if stdoutIsTTY() {
		// Home cursor and clear the screen so the next frame replaces the last.
		fmt.Fprint(os.Stdout, "\033[H\033[2J")
		return
	}
	fmt.Fprintln(os.Stdout)
}

// fetchResult is one provider's outcome in the aggregate view.
type fetchResult struct {
	name   string
	report *usage.Report
	err    error
}

// runAll fetches every provider concurrently. On a TTY it shows a fixed-order
// skeleton for configured providers and rewrites the view as each result
// arrives. Non-TTY and --json/--yaml wait for the fetches, then emit once: a
// provider that has not answered by httpx's timeout is reported as failed.
// With --watch, the whole view refreshes every watchInterval until interrupted.
func runAll(providers []provider) error {
	return maybeWatch(func(parent context.Context) error {
		ctx, cancel := context.WithTimeout(fetchContext(parent), commandTimeout(defaultAggregateTimeout))
		defer cancel()

		if structured() {
			return runAllStructured(ctx, providers)
		}
		if stdoutIsTTY() {
			return runAllLive(ctx, providers)
		}
		return runAllBatch(ctx, providers)
	})
}

func runAllStructured(ctx context.Context, providers []provider) error {
	results := fetchAnswered(ctx, providers)
	now := time.Now()
	out := map[string]any{}
	for _, r := range results {
		switch {
		case r.err == nil:
			if r.report != nil && r.report.EvaluatedAt.IsZero() {
				r.report.EvaluatedAt = now
			}
			out[strings.ToLower(r.name)] = r.report
		case usage.IsNotConfigured(r.err):
			// Skip providers the user doesn't use.
		default:
			out[strings.ToLower(r.name)] = map[string]string{"error": r.err.Error()}
		}
	}
	return emit(out)
}

// runAllBatch waits for the providers, then prints in fixed provider order.
// Used when stdout is not a TTY (pipes, redirects).
func runAllBatch(ctx context.Context, providers []provider) error {
	results := fetchAnswered(ctx, providers)
	now := time.Now()

	var reports []*usage.Report
	for _, r := range results {
		if r.err == nil {
			reports = append(reports, r.report)
		}
	}
	labelWidth := usage.LabelWidth(reports...)

	shown := 0
	for _, r := range results {
		if r.err != nil && usage.IsNotConfigured(r.err) {
			continue
		}
		if shown > 0 {
			fmt.Fprintln(os.Stdout)
		}
		shown++
		if r.err != nil {
			writeProviderError(os.Stdout, r.name, r.err)
			continue
		}
		usage.RenderAligned(os.Stdout, r.report, now, labelWidth)
	}
	if shown == 0 {
		fmt.Fprintln(os.Stdout, "No configured providers found. Log in to at least one provider.")
	}
	return nil
}

// configProbeGrace is how long we wait for cheap NotConfigured probes before
// painting the first skeleton, so providers the user doesn't use rarely flash.
const configProbeGrace = 80 * time.Millisecond

// slot is one provider's live-view state.
type slot struct {
	name   string
	done   bool
	skip   bool // not configured — omit from the view
	report *usage.Report
	err    error
}

// runAllLive paints a fixed-order skeleton, then rewrites the view in place as
// each provider finishes. Unconfigured providers are dropped as soon as their
// fetch reports NotConfigured.
func runAllLive(ctx context.Context, providers []provider) error {
	slots := make([]slot, len(providers))
	for i, p := range providers {
		slots[i].name = p.name
	}

	type event struct {
		i      int
		report *usage.Report
		err    error
	}
	ch := make(chan event, len(providers))
	for i, p := range providers {
		go func(i int, p provider) {
			r, err := p.fetch(ctx)
			ch <- event{i: i, report: r, err: err}
		}(i, p)
	}

	now := time.Now()
	printedLines := 0
	remaining := len(providers)
	painted := false

	grace := time.NewTimer(configProbeGrace)
	defer grace.Stop()
	var graceC <-chan time.Time = grace.C

	paint := func() {
		printedLines = paintLive(os.Stdout, slots, now, printedLines)
		painted = true
	}

	for remaining > 0 {
		select {
		case ev := <-ch:
			remaining--
			s := &slots[ev.i]
			s.done = true
			if usage.IsNotConfigured(ev.err) {
				s.skip = true
			} else {
				s.report = ev.report
				s.err = ev.err
			}
			// Paint once the grace window has opened, or immediately when the
			// last fetch returns (so a single slow provider still shows).
			if painted || graceC == nil || remaining == 0 {
				paint()
			}
		case <-graceC:
			graceC = nil
			paint()
		}
	}
	// If every provider was unconfigured and grace never forced a paint with
	// content, ensure the empty-state message is shown.
	if !painted {
		paint()
	}
	return nil
}

// paintLive rewrites the aggregate view from the top of the previous frame.
// Returns the number of lines just printed (for the next cursor-up).
func paintLive(w io.Writer, slots []slot, now time.Time, prevLines int) int {
	var body strings.Builder
	writeLiveBody(&body, slots, now)
	content := body.String()

	if prevLines > 0 {
		// Move to the start of the previous frame and clear downward.
		fmt.Fprintf(w, "\033[%dA\033[J", prevLines)
	}
	fmt.Fprint(w, content)

	if content == "" {
		return 0
	}
	return strings.Count(content, "\n")
}

// writeLiveBody renders the current fixed-order view into b.
func writeLiveBody(b *strings.Builder, slots []slot, now time.Time) {
	var reports []*usage.Report
	for _, s := range slots {
		if s.done && !s.skip && s.err == nil && s.report != nil {
			reports = append(reports, s.report)
		}
	}
	labelWidth := usage.LabelWidth(reports...)

	shown := 0
	allDone := true
	for _, s := range slots {
		if s.skip {
			continue
		}
		if !s.done {
			allDone = false
		}
		if shown > 0 {
			b.WriteByte('\n')
		}
		shown++
		switch {
		case !s.done:
			writeSkeleton(b, s.name)
		case s.err != nil:
			writeProviderError(b, s.name, s.err)
		default:
			usage.RenderAligned(b, s.report, now, labelWidth)
		}
	}
	if shown == 0 && allDone {
		b.WriteString("No configured providers found. Log in to at least one provider.\n")
	}
}

func writeSkeleton(w io.Writer, name string) {
	fmt.Fprintln(w, name)
	fmt.Fprintln(w, strings.Repeat("─", len(name)))
	fmt.Fprintln(w, "  …")
}

func writeProviderError(w io.Writer, name string, err error) {
	fmt.Fprintln(w, name)
	fmt.Fprintln(w, strings.Repeat("─", len(name)))
	fmt.Fprintf(w, "  %s\n", err.Error())
}

// fetchAll runs every provider concurrently and returns results in the same
// order as providers.
func fetchAll(ctx context.Context, providers []provider) []fetchResult {
	return fetchWithin(ctx, providers, 0)
}

// fetchAnswered is fetchAll for output that is printed once: it returns when
// every provider has answered or httpx's timeout has passed, whichever is
// first, so that one provider that does not answer cannot hold the others.
// A single request already fails at that timeout; what runs past it is a
// provider that makes several in series, or waits on something else (its own
// CLI, the Keychain).
func fetchAnswered(ctx context.Context, providers []provider) []fetchResult {
	return fetchWithin(ctx, providers, fetchAnsweredDeadline())
}

// fetchWithin runs every provider concurrently and returns results in the same
// order as providers. A provider that has not answered within deadline is
// reported as failed and its context is cancelled; zero waits for all of them.
func fetchWithin(ctx context.Context, providers []provider, deadline time.Duration) []fetchResult {
	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var late <-chan time.Time
	if deadline > 0 {
		timer := time.NewTimer(deadline)
		defer timer.Stop()
		late = timer.C
	}

	results := make([]fetchResult, len(providers))
	type answer struct {
		i      int
		report *usage.Report
		err    error
	}
	// Buffered, so a provider that answers after the deadline does not block.
	ch := make(chan answer, len(providers))
	for i, p := range providers {
		results[i] = fetchResult{name: p.name, err: fmt.Errorf("did not answer within %s", deadline)}
		go func(i int, p provider) {
			r, err := p.fetch(fetchCtx)
			ch <- answer{i: i, report: r, err: err}
		}(i, p)
	}
	for remaining := len(providers); remaining > 0; remaining-- {
		select {
		case a := <-ch:
			results[a.i] = fetchResult{name: providers[a.i].name, report: a.report, err: a.err}
		case <-late:
			return results
		}
	}
	return results
}

func stdoutIsTTY() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}
