package agent

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
)

// GapCandidateKind classifies deterministic hard facts extracted from compacted messages.
const (
	GapKindUUID       = "uuid"
	GapKindFDBURI     = "fdb_uri"
	GapKindFilePath   = "file_path"
	GapKindBacktick   = "backtick"
	GapKindIdentifier = "identifier"
	GapKindConstraint = "constraint"
)

// GapCandidate represents a single verbatim hard fact or user constraint extracted from
// compacted messages that must not be silently dropped by summarization.
type GapCandidate struct {
	Kind       string
	Value      string
	SourceRole string
}

// GapAuditReport summarizes the deterministic Gap Audit & gapBackstop backfill pass.
type GapAuditReport struct {
	TotalCandidates int
	RetainedInDraft int
	DropProven      int
	Backfilled      int
	FinalRetained   int
}

// RetentionRate returns the fraction of non-drop-proven hard facts preserved in the final summary.
func (r GapAuditReport) RetentionRate() float64 {
	denom := r.TotalCandidates - r.DropProven
	if denom <= 0 {
		return 1.0
	}
	return float64(r.FinalRetained) / float64(denom)
}

var (
	reGapUUID       = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reGapFDBURI     = regexp.MustCompile(`fdb://[^\s\)\]\>"'\x60,，。；！？]+`)
	reGapFilePath   = regexp.MustCompile(`(?:^|[\s(\["'\x60:,：])((?:\.{0,2}/)?(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\.[A-Za-z0-9_.-]{1,16})`)
	reGapBacktick   = regexp.MustCompile("`([^`\\n\\r]{2,120})`")
	reGapIdentifier = regexp.MustCompile(`\b(?:ERR_[A-Z0-9_]+|ADR-\d{3,5}|PM-\d{2,5}|PR-\d{1,4}|HTTP\s*[45]\d{2}|CVE-\d{4}-\d{4,7}|[A-Z]{2,6}-\d{3,6})\b`)
	reGapConstraint = regexp.MustCompile(`(?i)(?:不要|禁止|必须|严禁|绝不|切勿|不得|不可|不能|只允许|务必|\bnever\b|\balways\b|\bmust\s+not\b|\bmust\b|\bdo\s+not\b|\bdon't\b|\bforbidden\b|\bprohibited\b|\bstrictly\b)`)
	reDropMarkers   = regexp.MustCompile(`(?i)(?:superseded|obsolete|deprecated|replaced\s+by|no\s+longer\s+(?:needed|used|applies)|已废弃|已替换|已取消|不再适用|已解除)`)
)

// ExtractGapCandidates deterministically scans compacted messages using pure-Go regular
// expressions to collect UUIDs, fdb:// URIs, file paths, backtick exact tokens, error/ADR/ticket
// identifiers, and verbatim user constraint clauses.
func ExtractGapCandidates(msgs []gateway.ChatMessage) []GapCandidate {
	var out []GapCandidate
	seenVal := make(map[string]struct{})
	seenConstraint := make(map[string]struct{})

	addFact := func(kind, val, role string) {
		v := strings.TrimSpace(val)
		if v == "" {
			return
		}
		if kind == GapKindFDBURI {
			v = strings.TrimRight(v, ".,;:!?。，；：！？")
		}
		if v == "" {
			return
		}
		if _, dup := seenVal[v]; dup {
			return
		}
		seenVal[v] = struct{}{}
		out = append(out, GapCandidate{
			Kind:       kind,
			Value:      v,
			SourceRole: role,
		})
	}

	addConstraint := func(clause, role string) {
		c := strings.TrimSpace(strings.Trim(clause, `"'“”「」`))
		runes := []rune(c)
		if len(runes) < 4 {
			return
		}
		if len(runes) > 220 {
			c = string(runes[:220])
		}
		norm := normalizeConstraintText(c)
		if norm == "" {
			return
		}
		if _, dup := seenConstraint[norm]; dup {
			return
		}
		seenConstraint[norm] = struct{}{}
		out = append(out, GapCandidate{
			Kind:       GapKindConstraint,
			Value:      c,
			SourceRole: role,
		})
	}

	for _, m := range msgs {
		if m.Role == "system" {
			continue
		}
		text := m.Content
		if text == "" {
			continue
		}

		// 1. UUIDs
		for _, match := range reGapUUID.FindAllString(text, -1) {
			addFact(GapKindUUID, match, m.Role)
		}
		// 2. fdb:// URIs
		for _, match := range reGapFDBURI.FindAllString(text, -1) {
			addFact(GapKindFDBURI, match, m.Role)
		}
		// 3. File paths (skip URLs matched as paths)
		for _, sub := range reGapFilePath.FindAllStringSubmatch(text, -1) {
			if len(sub) < 2 {
				continue
			}
			p := strings.TrimSpace(sub[1])
			if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") || strings.HasPrefix(p, "fdb://") {
				continue
			}
			addFact(GapKindFilePath, p, m.Role)
		}
		// 4. Backtick exact values
		for _, sub := range reGapBacktick.FindAllStringSubmatch(text, -1) {
			if len(sub) < 2 {
				continue
			}
			tok := strings.TrimSpace(sub[1])
			if tok == "" || strings.HasPrefix(tok, "fdb://") {
				continue
			}
			addFact(GapKindBacktick, tok, m.Role)
		}
		// 5. Structured identifiers (ERR_*, ADR-*, PM-*, PR-*, HTTP 4xx/5xx, ticket IDs)
		for _, match := range reGapIdentifier.FindAllString(text, -1) {
			addFact(GapKindIdentifier, match, m.Role)
		}
		// 6. User constraints in original language
		if m.Role == "user" {
			// Skip synthetic context_summary wrappers when scanning for raw user constraints;
			// constraints inside an existing summary are already under ## Constraints.
			if strings.HasPrefix(strings.TrimSpace(text), "<context_summary>") {
				continue
			}
			for _, clause := range splitConstraintClauses(text) {
				if reGapConstraint.MatchString(clause) {
					addConstraint(clause, m.Role)
				}
			}
		}
	}

	return out
}

// IsDropProven reports whether cand has been explicitly proven obsolete, superseded, or lifted
// in the draft summary's Done/Decisions lines (or by a later user message), and therefore may
// safely be omitted by gapBackstop.
func IsDropProven(cand GapCandidate, draftSummary string, msgs []gateway.ChatMessage) bool {
	val := strings.TrimSpace(cand.Value)
	if val == "" {
		return true
	}

	// Check explicit supersession/obsolescence lines inside the draft summary's Done / Decisions.
	for _, line := range strings.Split(draftSummary, "\n") {
		if strings.Contains(line, val) && reDropMarkers.MatchString(line) {
			return true
		}
	}

	// For constraints, check if a later user message explicitly lifted/cancelled it.
	if cand.Kind == GapKindConstraint {
		normVal := normalizeConstraintText(val)
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role != "user" {
				continue
			}
			txt := msgs[i].Content
			if reDropMarkers.MatchString(txt) && strings.Contains(normalizeConstraintText(txt), normVal) {
				return true
			}
		}
	}

	return false
}

// AuditAndBackfillGaps executes Step 4 (deterministic pure-Go regex Gap Audit + gapBackstop):
//   - Scans compactedMsgs for UUIDs, fdb:// URIs, file paths, backtick values, structured IDs,
//     and verbatim user constraints.
//   - Filters out candidates already present in draftSummary or explicitly proven dropped.
//   - Deterministically backfills missing hard facts into `- **Hard facts (verbatim):**` and
//     missing user constraints into `## Constraints` (quoted verbatim in original language).
func AuditAndBackfillGaps(draftSummary string, compactedMsgs []gateway.ChatMessage) (string, GapAuditReport) {
	normalized := NormalizeAnchoredSummary(draftSummary)
	candidates := ExtractGapCandidates(compactedMsgs)
	report := GapAuditReport{
		TotalCandidates: len(candidates),
	}
	if len(candidates) == 0 {
		return normalized, report
	}

	normDraftConstraint := normalizeConstraintText(normalized)
	var (
		missingCriticalFacts []string
		missingSecondary     []string
		missingConstraints   []string
	)

	for _, c := range candidates {
		present := false
		if c.Kind == GapKindConstraint {
			present = strings.Contains(normDraftConstraint, normalizeConstraintText(c.Value))
		} else {
			present = strings.Contains(normalized, c.Value)
		}
		if present {
			report.RetainedInDraft++
			continue
		}
		if IsDropProven(c, normalized, compactedMsgs) {
			report.DropProven++
			continue
		}
		switch c.Kind {
		case GapKindConstraint:
			missingConstraints = append(missingConstraints, c.Value)
		case GapKindUUID, GapKindFDBURI, GapKindIdentifier, GapKindFilePath:
			missingCriticalFacts = append(missingCriticalFacts, c.Value)
		default:
			missingSecondary = append(missingSecondary, c.Value)
		}
		report.Backfilled++
	}

	const maxSecondaryBackfill = 64
	if len(missingSecondary) > maxSecondaryBackfill {
		dropped := len(missingSecondary) - maxSecondaryBackfill
		missingSecondary = missingSecondary[:maxSecondaryBackfill]
		report.Backfilled -= dropped
	}
	missingFacts := append(missingCriticalFacts, missingSecondary...)

	finalSummary := normalized
	if len(missingFacts) > 0 {
		finalSummary = backfillHardFactsLine(finalSummary, missingFacts)
	}
	if len(missingConstraints) > 0 {
		finalSummary = backfillConstraintsSection(finalSummary, missingConstraints)
	}
	report.FinalRetained = report.RetainedInDraft + report.Backfilled
	return finalSummary, report
}

func backfillHardFactsLine(summary string, missingFacts []string) string {
	const prefix = "- **Hard facts (verbatim):**"
	lines := strings.Split(summary, "\n")
	formatted := make([]string, 0, len(missingFacts))
	for _, f := range missingFacts {
		formatted = append(formatted, fmt.Sprintf("`%s`", f))
	}
	addition := strings.Join(formatted, ", ")

	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), prefix))
			if rest == "" || strings.EqualFold(rest, "None") {
				lines[i] = prefix + " " + addition
			} else {
				lines[i] = prefix + " " + rest + ", " + addition
			}
			return strings.Join(lines, "\n")
		}
	}
	return summary + "\n" + prefix + " " + addition
}

func backfillConstraintsSection(summary string, missingConstraints []string) string {
	lines := strings.Split(summary, "\n")
	secIdx := -1
	nextSecIdx := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "## Constraints" {
			secIdx = i
			continue
		}
		if secIdx >= 0 && strings.HasPrefix(trimmed, "## ") {
			nextSecIdx = i
			break
		}
	}
	if secIdx < 0 {
		var sb strings.Builder
		sb.WriteString(strings.TrimRight(summary, "\n"))
		sb.WriteString("\n\n## Constraints\n")
		for _, c := range missingConstraints {
			fmt.Fprintf(&sb, "- %q\n", c)
		}
		return strings.TrimRight(sb.String(), "\n")
	}

	// Replace placeholder "- None" inside ## Constraints if present.
	cleaned := make([]string, 0, len(lines)+len(missingConstraints))
	cleaned = append(cleaned, lines[:secIdx+1]...)
	for i := secIdx + 1; i < nextSecIdx; i++ {
		t := strings.TrimSpace(lines[i])
		if t == "- None" || t == "None" {
			continue
		}
		cleaned = append(cleaned, lines[i])
	}
	// Remove trailing blank lines right before insertion so items stay grouped.
	for len(cleaned) > secIdx+1 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}
	for _, c := range missingConstraints {
		cleaned = append(cleaned, fmt.Sprintf("- %q", c))
	}
	if nextSecIdx < len(lines) {
		cleaned = append(cleaned, "")
		cleaned = append(cleaned, lines[nextSecIdx:]...)
	}
	return strings.Join(cleaned, "\n")
}

func splitConstraintClauses(text string) []string {
	var clauses []string
	// Strip XML envelope tags if present on a replayed user turn so we only inspect user prose.
	cleaned := stripEnvelopeXMLTags(text)
	for _, rawLine := range strings.Split(cleaned, "\n") {
		line := strings.TrimSpace(strings.TrimLeft(rawLine, "-*•0123456789.) "))
		if line == "" {
			continue
		}
		// Split on CJK/ASCII sentence delimiters without breaking URLs or decimals.
		parts := splitSentenceBoundaries(line)
		for _, p := range parts {
			if t := strings.TrimSpace(p); t != "" {
				clauses = append(clauses, t)
			}
		}
	}
	return clauses
}

func stripEnvelopeXMLTags(text string) string {
	tags := []string{
		"workspace_env",
		"memory_snapshot",
		"memory_delta",
		"skill_activated",
		"project_context",
		"available_deferred_tools",
	}
	out := text
	for _, tag := range tags {
		openPrefix := "<" + tag
		closeTag := "</" + tag + ">"
		for {
			start := strings.Index(out, openPrefix)
			if start < 0 {
				break
			}
			end := strings.Index(out[start:], closeTag)
			if end < 0 {
				break
			}
			out = out[:start] + out[start+end+len(closeTag):]
		}
	}
	return out
}

func splitSentenceBoundaries(s string) []string {
	var out []string
	start := 0
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		isBreak := r == '。' || r == '！' || r == '；' || r == '!' || r == ';'
		if !isBreak && r == '.' {
			// Treat ASCII period as sentence boundary only when followed by whitespace or EOL
			// (preserves filenames like `server/internal/foo.go` and decimals like `0.95`).
			if i+1 == len(runes) || runes[i+1] == ' ' || runes[i+1] == '\t' {
				isBreak = true
			}
		}
		if isBreak {
			if seg := strings.TrimSpace(string(runes[start:i])); seg != "" {
				out = append(out, seg)
			}
			start = i + 1
		}
	}
	if start < len(runes) {
		if seg := strings.TrimSpace(string(runes[start:])); seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func normalizeConstraintText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}
