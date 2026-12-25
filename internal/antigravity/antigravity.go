// Package antigravity reads usage from the installed agy CLI.
package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/McKean/aiquokka/internal/usage"
)

type usageResponse struct {
	Status  string `json:"status"`
	Command struct {
		Data struct {
			Groups []quotaGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type quotaGroup struct {
	Name    string        `json:"name"`
	Buckets []quotaBucket `json:"buckets"`
}

type quotaBucket struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time"`
	Disabled          bool     `json:"disabled"`
}

var (
	unsupportedUsage = regexp.MustCompile(`(?im)unknown command:?\s+["'\x60]?usage\b|unexpected argument:?\s+["'\x60]?usage\b|^\s*usage:\s*agy(?:\s+[\[<]|\s*$)`)
	loginRequired    = regexp.MustCompile(`(?i)\b(unauthenticated|not[ _-]authenticated|(log|sign)[ _-]?in([ _-]required)?|not (logged|signed) in|authentication required)\b`)
)

// Fetch leaves authentication and token refresh to agy. Older versions
// expose usage only as a slash command.
func Fetch(ctx context.Context) (*usage.Report, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	report, err := runUsage(ctx, "usage", "--json")
	if errors.Is(err, errUnsupportedUsage) {
		return runUsage(ctx, "-p", "/usage", "--output-format", "json")
	}
	return report, err
}

var errUnsupportedUsage = errors.New("agy does not support the usage command")

func runUsage(ctx context.Context, args ...string) (*usage.Report, error) {
	cmd := exec.CommandContext(ctx, "agy", args...)
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("agy usage: %w", ctx.Err())
	}
	if errors.Is(err, exec.ErrNotFound) {
		return nil, usage.NotConfigured("agy not found on PATH — install Antigravity CLI")
	}

	var resp usageResponse
	decodeErr := json.Unmarshal(out, &resp)
	if err == nil && decodeErr == nil && resp.Status == "SUCCESS" {
		return reportForGroups(resp.Command.Data.Groups)
	}

	// Root help can itself list a login command.
	if decodeErr != nil && (unsupportedUsage.Match(out) || unsupportedUsage.Match(stderr.Bytes())) {
		return nil, errUnsupportedUsage
	}
	if loginRequired.Match(out) || loginRequired.Match(stderr.Bytes()) {
		return nil, usage.NotConfigured("Antigravity is not signed in — run agy to sign in")
	}
	if err != nil {
		return nil, fmt.Errorf("running agy usage: %w", err)
	}
	if decodeErr != nil {
		return nil, errors.New("invalid JSON from agy usage")
	}
	return nil, errors.New("agy usage did not return SUCCESS")
}

// bucketLabel turns a quota bucket's window length into the bar label
// ("Weekly", "5h"). Unknown windows keep the display name without the trailing
// " Remaining".
func bucketLabel(window, name string) string {
	switch window {
	case "weekly":
		return "Weekly"
	case "5h":
		return "5h"
	}
	return strings.TrimSuffix(name, " Remaining")
}

func reportForGroups(groups []quotaGroup) (*usage.Report, error) {
	report := &usage.Report{Provider: "Antigravity", Plan: "Usage"}
	disabledBuckets := 0
	for _, group := range groups {
		for _, b := range group.Buckets {
			if b.Disabled {
				disabledBuckets++
				continue
			}
			bucketName := b.Name
			if bucketName == "" {
				bucketName = b.ID
			}
			if bucketName == "" || group.Name == "" {
				continue
			}
			// Keep the <group>/<bucket-display-name> slug format used by prior
			// versions so callers filtering by Window.ID keep working.
			w := usage.Window{
				ID:    usage.Slug(group.Name) + "/" + usage.Slug(bucketName),
				Label: fmt.Sprintf("%s - %s", group.Name, bucketLabel(b.Window, bucketName)),
			}
			if b.ResetTime != "" {
				if t, err := time.Parse(time.RFC3339Nano, b.ResetTime); err == nil {
					w.ResetsAt = t
				}
			}
			if b.RemainingFraction != nil && !w.ResetsAt.IsZero() {
				used := math.Max(0, math.Min(100, (1.0-*b.RemainingFraction)*100.0))
				w.UsedPercent = &used
			}
			switch b.Window {
			case "weekly":
				w.Duration = 7 * 24 * time.Hour
			case "5h":
				w.Duration = 5 * time.Hour
			}
			report.Windows = append(report.Windows, w)
		}
	}

	if len(report.Windows) == 0 {
		if disabledBuckets > 0 {
			report.Extra = append(report.Extra, usage.Fact{
				Label: "Usage",
				Value: "disabled — no active quota windows reported",
			})
			return report, nil
		}
		return nil, fmt.Errorf("no quota buckets in Antigravity quota response")
	}
	return report, nil
}
