package v2

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const (
	subagentResultsKind  = "hush.subagent.results"
	subagentMergePrompt  = "Your subagents finished, and their results are in the previous message. Continue the task with them."
	subagentFoldMinLines = 12
	subagentExpandedMax  = 8
)

var reSubagentResultLine = regexp.MustCompile(`^Subagent\s+([1-9][0-9]{0,15})\s*·\s*(\S+)`)

type cardID struct{ entry, worker sdk.ID }
type cardToggle struct {
	id       cardID
	expanded bool
}

func isSubagentResultsEntry(e sdk.Entry) bool {
	return e.Kind == subagentResultsKind
}

func isSubagentMergeInput(e sdk.Entry) bool {
	if e.Kind != "pi.user" || len(e.Messages) != 1 || e.Messages[0].Role != "user" {
		return false
	}
	var b strings.Builder
	for _, blk := range e.Messages[0].Blocks {
		if blk.Type == "text" {
			b.WriteString(blk.Text)
		}
	}
	return strings.TrimSpace(b.String()) == subagentMergePrompt
}

type subagentCardSpec struct {
	workerID sdk.ID
	status   string
}

func parseSubagentResultEntry(e sdk.Entry) []subagentCardSpec {
	var specs []subagentCardSpec
	for _, msg := range e.Messages {
		for _, blk := range msg.Blocks {
			if blk.Type != "text" {
				continue
			}
			for _, ln := range strings.Split(blk.Text, "\n") {
				ln = strings.TrimSpace(ln)
				if m := reSubagentResultLine.FindStringSubmatch(ln); len(m) == 3 {
					wid := sdk.ID(m[1])
					specs = append(specs, subagentCardSpec{
						workerID: wid,
						status:   m[2],
					})
				}
			}
		}
	}
	return specs
}

// Use only the committed result for status. A worker watch can arrive later
// or still describe a running worker. Its public text is a preview, not a
// structured review from which to infer severities, counts or filenames.
func renderSubagentResultEntry(store *Store, e sdk.Entry, pal *theme.Palette, bodyW int, expandedMap map[cardID]bool) cachedEntry {
	out := cachedEntry{cardToggleYs: make(map[int]cardToggle), cardOpenLogYs: make(map[int]sdk.ID)}
	innerW := max(1, bodyW-2)
	appendLine := func(content string) {
		line := pal.Ink(theme.RoleSubagent, "▎ ") + text.Fit(content, innerW)
		out.lines = append(out.lines, "  "+pal.PaintChrome(line)+" ")
	}
	for _, spec := range parseSubagentResultEntry(e) {
		if len(out.lines) > 0 {
			out.lines = append(out.lines, text.Spaces(bodyW+3))
		}
		id := cardID{entry: e.ID, worker: spec.workerID}
		worker, found := store.FindSubagent(spec.workerID)
		title := "subagent #" + string(spec.workerID)
		model, report := "", ""
		if found {
			w := worker.Worker
			title = FormatAgentRole(w)
			model = FormatShortModel(w.Model)
			report = strings.TrimSpace(w.Text)
			if report == "" {
				report = strings.TrimSpace(w.Detail)
			}
		}
		lines := 0
		if report != "" {
			lines = 1 + strings.Count(report, "\n")
		}
		expanded, ok := expandedMap[id]
		if !ok {
			expanded = lines > 0 && lines <= subagentFoldMinLines
		}
		hit := cardToggle{id: id, expanded: expanded}
		mark, hint := "", ""
		if lines > 0 {
			mark, hint = "▸ ", "click to expand"
			if expanded {
				mark, hint = "▾ ", "click to fold"
			}
			out.cardToggleYs[len(out.lines)] = hit
		}
		left := pal.Ink(theme.RoleSubagent, mark) + pal.Ink(theme.RoleStrong, title)
		if model != "" {
			left += pal.Ink(theme.RoleQuiet, " · "+model)
		}
		statusRole := theme.RoleQuiet
		switch spec.status {
		case "ok":
			statusRole = theme.RoleSuccess
		case "failed", "timed_out":
			statusRole = theme.RoleError
		}
		left += pal.Ink(theme.RoleQuiet, " · ") + pal.Ink(statusRole, text.OneLine(spec.status))
		if text.Width(left)+len(hint)+2 > innerW {
			hint = ""
		}
		appendLine(joinLeftRight(left, pal.Ink(theme.RoleQuiet, hint)+" ", innerW))
		if lines == 0 {
			continue
		}
		if !expanded {
			out.cardToggleYs[len(out.lines)] = hit
			appendLine(pal.Ink(theme.RoleQuiet, fmt.Sprintf("  %d lines", lines)))
			continue
		}
		shown := min(subagentExpandedMax, lines)
		for range shown {
			var line string
			line, report, _ = strings.Cut(report, "\n")
			out.cardToggleYs[len(out.lines)] = hit
			appendLine("  " + pal.Ink(theme.RoleSecondary, text.Truncate(text.OneLine(line), max(1, innerW-3))))
		}
		footer := "  "
		if lines > shown {
			footer += pal.Ink(theme.RoleQuiet, fmt.Sprintf("+%d more · ", lines-shown))
		}
		out.cardOpenLogYs[len(out.lines)] = spec.workerID
		appendLine(footer + pal.Ink(theme.RoleAccent, "alt+f") + pal.Ink(theme.RoleQuiet, " full report"))
	}
	if len(out.lines) == 0 {
		appendLine(pal.Ink(theme.RoleQuiet, "Subagent results"))
	}
	return out
}
