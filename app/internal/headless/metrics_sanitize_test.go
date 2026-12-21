package headless

import (
	"bytes"
	"strings"
	"testing"

	"github.com/javiermolinar/hush/sdk"
)

func TestMetricCellVisualizesControls(t *testing.T) {
	const ordinary = "openai-codex/gpt-5-mini"
	if got := metricCell(ordinary); got != ordinary {
		t.Fatalf("ordinary cell changed: %q", got)
	}
	const unsafe = "bad\x1b[31m\tname\nnext"
	got := metricCell(unsafe)
	for _, want := range []string{`\x1b`, `\t`, `\n`} {
		if !strings.Contains(got, want) {
			t.Fatalf("metricCell(%q) = %q, missing %q", unsafe, got, want)
		}
	}
	if strings.Contains(got, "\x1b") || strings.Contains(got, "\t") || strings.Contains(got, "\n") {
		t.Fatalf("metricCell retained a raw control: %q", got)
	}
}

func TestMetricsTablesVisualizeExternalCells(t *testing.T) {
	const unsafe = "bad\x1b[31m\tname\nnext"
	tests := []struct {
		name   string
		format func(*bytes.Buffer) error
	}{
		{"breakdown", func(out *bytes.Buffer) error {
			return formatMetricsBreakdown(out, sdk.MetricsBreakdown{By: sdk.MetricsBreakdownByModel, Rows: []sdk.MetricsBreakdownRow{{Label: unsafe}}})
		}},
		{"series", func(out *bytes.Buffer) error {
			return formatMetricsSeries(out, sdk.MetricsSeries{GroupBy: sdk.MetricsSeriesGroupByModel, Points: []sdk.MetricsSeriesPoint{{GroupLabel: unsafe}}})
		}},
		{"outliers", func(out *bytes.Buffer) error {
			return formatMetricsOutliers(out, sdk.MetricsOutliers{Items: []sdk.MetricsOutlier{{ThreadID: "7", ThreadTitle: unsafe, WorkspaceName: unsafe, Model: unsafe, Reasons: []string{unsafe}}}})
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := tc.format(&out); err != nil {
				t.Fatal(err)
			}
			text := out.String()
			if strings.Contains(text, "\x1b") {
				t.Fatalf("raw ESC reached terminal output: %q", text)
			}
			for _, want := range []string{`\x1b`, `\t`, `\n`} {
				if !strings.Contains(text, want) {
					t.Fatalf("output missing visible control %q: %q", want, text)
				}
			}
		})
	}
}
