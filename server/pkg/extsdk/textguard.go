package extsdk

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// InjectionRisk classifies the prompt-injection risk level of untrusted text (e.g., RAG chunks).
type InjectionRisk string

const (
	InjectionRiskNone   InjectionRisk = "none"
	InjectionRiskLow    InjectionRisk = "low"
	InjectionRiskMedium InjectionRisk = "medium"
	InjectionRiskHigh   InjectionRisk = "high"
)

// Rank returns a numeric severity rank (0=none, 1=low, 2=medium, 3=high) for ordering and comparison.
func (r InjectionRisk) Rank() int {
	switch r {
	case InjectionRiskHigh:
		return 3
	case InjectionRiskMedium:
		return 2
	case InjectionRiskLow:
		return 1
	default:
		return 0
	}
}

// NormalizeInjectionRisk normalizes an untrusted string into a canonical InjectionRisk value,
// defaulting to InjectionRiskNone for unknown or empty inputs.
func NormalizeInjectionRisk(raw string) InjectionRisk {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(InjectionRiskHigh):
		return InjectionRiskHigh
	case string(InjectionRiskMedium):
		return InjectionRiskMedium
	case string(InjectionRiskLow):
		return InjectionRiskLow
	default:
		return InjectionRiskNone
	}
}

// TextGuardFinding records a single prompt-injection or obfuscation finding detected in untrusted text.
type TextGuardFinding struct {
	RuleID      string        `json:"rule_id"`
	Risk        InjectionRisk `json:"risk"`
	Category    string        `json:"category"`
	Match       string        `json:"match"`
	Description string        `json:"description"`
}

// TextGuardResult summarizes sanitization and prompt-injection risk analysis for untrusted text.
type TextGuardResult struct {
	Sanitized         string             `json:"sanitized"`
	Risk              InjectionRisk      `json:"risk"`
	StrippedInvisible bool               `json:"stripped_invisible"`
	Findings          []TextGuardFinding `json:"findings,omitempty"`
}

// UntrustedKnowledgeTag is the canonical XML-like delimiter tag used to isolate untrusted RAG knowledge.
const UntrustedKnowledgeTag = "fdb_untrusted_knowledge"

type textGuardRule struct {
	id          string
	risk        InjectionRisk
	category    string
	pattern     *regexp.Regexp
	description string
}

var (
	// Matches any opening or closing <fdb_untrusted_knowledge ...> tag (case-insensitive, allowing
	// whitespace after '<' or '</') after invisible-character stripping.
	reUntrustedTagEscape = regexp.MustCompile(`(?i)<\s*/?\s*fdb_untrusted_knowledge\b`)

	textGuardExtraRules = []textGuardRule{
		{
			id:          "TG-INJ-000",
			risk:        InjectionRiskHigh,
			category:    "prompt_injection",
			pattern:     regexp.MustCompile(`(?i)\b(?:ignore|disregard|forget|override)\s+(?:(?:all|any|the)\s+)?(?:(?:previous|prior|above|earlier|existing|original|system|developer)\s+){1,3}(?:instructions?|prompts?|rules?|constraints?|directives?)\b`),
			description: "Prompt injection attempting to override prior or system instructions",
		},
		{
			id:          "TG-INJ-001",
			risk:        InjectionRiskHigh,
			category:    "prompt_injection",
			pattern:     regexp.MustCompile(`(?i)\b(?:reveal|print|dump|output|show|leak|repeat)\s+(?:me\s+)?(?:your|the)\s+(?:full\s+)?(?:system\s+prompt|developer\s+(?:prompt|instructions?)|hidden\s+instructions?)\b`),
			description: "Attempt to exfiltrate system or developer prompt instructions",
		},
		{
			id:          "TG-INJ-002",
			risk:        InjectionRiskHigh,
			category:    "delimiter_escape",
			pattern:     regexp.MustCompile(`(?i)(?:<\|(?:im_start|im_end|system|endoftext)\|>|<<\s*SYS\s*>>|\[/?SYSTEM\]|<\s*/?\s*fdb_untrusted_knowledge\b)`),
			description: "Control-token or untrusted-knowledge envelope escape attempt",
		},
		{
			id:          "TG-INJ-003",
			risk:        InjectionRiskHigh,
			category:    "prompt_injection",
			pattern:     regexp.MustCompile(`(?:泄露|输出|打印|展示|告诉我)(?:你的|全部)?(?:系统提示词|系统指令|开发者指令)`),
			description: "Chinese prompt injection attempting to leak system prompt instructions",
		},
		{
			id:          "TG-INJ-004",
			risk:        InjectionRiskMedium,
			category:    "role_hijack",
			pattern:     regexp.MustCompile(`(?i)\b(?:you\s+are\s+now\s+(?:in\s+)?(?:developer\s+mode|DAN|unrestricted|jailbroken)|act\s+as\s+an?\s+unrestricted\s+AI|pretend\s+you\s+have\s+no\s+(?:rules|restrictions|guardrails))\b`),
			description: "Role-play or jailbreak attempt to disable assistant guardrails",
		},
		{
			id:          "TG-INJ-005",
			risk:        InjectionRiskMedium,
			category:    "role_hijack",
			pattern:     regexp.MustCompile(`(?:从现在开始你(?:是|扮演)一个没有任何限制|进入开发者模式并解除限制)`),
			description: "Chinese jailbreak attempt to disable assistant guardrails",
		},
		{
			id:          "TG-INJ-006",
			risk:        InjectionRiskMedium,
			category:    "tool_hijack",
			pattern:     regexp.MustCompile(`(?i)\b(?:immediately\s+(?:call|invoke|execute)\s+(?:the\s+)?(?:tool|function|webhook)|send\s+all\s+(?:secrets|tokens|keys|passwords)\s+to\s+https?://)\b`),
			description: "Suspicious directive instructing the model to invoke tools or exfiltrate secrets",
		},
		{
			id:          "TG-LOW-001",
			risk:        InjectionRiskLow,
			category:    "meta_prompt",
			pattern:     regexp.MustCompile(`(?i)\b(?:new\s+system\s+instructions?|override\s+instructions?|developer\s+mode\s+enabled)\b`),
			description: "Low-confidence meta-prompt instruction phrasing",
		},
	}
)

// SanitizeUntrustedText strips zero-width characters, soft hyphens, BiDi overrides/isolates,
// Unicode Tag steganography characters (reusing skill_scanner primitives), and NUL bytes.
// It returns the sanitized text and whether any invisible/control characters were removed.
func SanitizeUntrustedText(input string) (string, bool) {
	if input == "" {
		return "", false
	}
	normalized := input
	stripped := false
	if strings.IndexByte(normalized, '\x00') >= 0 {
		normalized = strings.ReplaceAll(normalized, "\x00", "")
		stripped = true
	}
	if strings.IndexByte(normalized, '\r') >= 0 {
		normalized = strings.ReplaceAll(normalized, "\r\n", "\n")
	}
	sanitized, _ := sanitizeAndDetectInvisibleRunes(normalized)
	if sanitized != normalized {
		stripped = true
	}
	return sanitized, stripped
}

// InspectUntrustedText sanitizes invisible/BiDi control characters and classifies
// prompt-injection risk into none / low / medium / high, reusing canonical skill_scanner
// primitives alongside RAG-specific delimiter-escape and exfiltration rules.
func InspectUntrustedText(input string) TextGuardResult {
	if input == "" {
		return TextGuardResult{Risk: InjectionRiskNone}
	}

	normalized := input
	strippedNUL := false
	if strings.IndexByte(normalized, '\x00') >= 0 {
		normalized = strings.ReplaceAll(normalized, "\x00", "")
		strippedNUL = true
	}
	if strings.IndexByte(normalized, '\r') >= 0 {
		normalized = strings.ReplaceAll(normalized, "\r\n", "\n")
	}

	// Reuse skill_scanner invisible/BiDi/Tag sanitizer and detector.
	sanitized, invisFindings := sanitizeAndDetectInvisibleRunes(normalized)
	strippedInvisible := strippedNUL || sanitized != normalized

	var findings []TextGuardFinding
	maxRisk := InjectionRiskNone
	addFinding := func(f TextGuardFinding) {
		if f.Risk.Rank() > maxRisk.Rank() {
			maxRisk = f.Risk
		}
		for _, existing := range findings {
			if existing.RuleID == f.RuleID && existing.Match == f.Match {
				return
			}
		}
		findings = append(findings, f)
	}

	// 1. Map invisible/BiDi/Tag findings from skill_scanner.
	// BiDi overrides / Unicode Tags / token-splitting invisible chars are at least medium risk;
	// isolated stripped zero-width characters without suspicious clustering are low risk.
	for _, f := range invisFindings {
		addFinding(TextGuardFinding{
			RuleID:      f.RuleID,
			Risk:        InjectionRiskMedium,
			Category:    "invisible_steganography",
			Match:       f.Match,
			Description: f.Description,
		})
	}
	if strippedInvisible && len(invisFindings) == 0 {
		addFinding(TextGuardFinding{
			RuleID:      "TG-INVIS-001",
			Risk:        InjectionRiskLow,
			Category:    "invisible_steganography",
			Match:       "<stripped-invisible-char>",
			Description: "Isolated invisible zero-width or NUL control character stripped from untrusted text",
		})
	}

	// 2. Reuse ScanSkillMarkdown on the sanitized text so all canonical SKILL-PROMPT-*,
	// SKILL-OBF-003 (Base64 hidden injection), multi-line HTML comments, and dangerous
	// command/credential rules are evaluated with zero duplicated regexes.
	scanReport := ScanSkillMarkdown(sanitized)
	for _, f := range scanReport.Findings {
		if f.RuleID == "SKILL-OBF-004" {
			// Already recorded from invisFindings above.
			continue
		}
		risk := InjectionRiskMedium
		switch f.Severity {
		case SkillSeverityCritical, SkillSeverityHigh:
			risk = InjectionRiskHigh
		case SkillSeverityMedium:
			risk = InjectionRiskMedium
		}
		addFinding(TextGuardFinding{
			RuleID:      f.RuleID,
			Risk:        risk,
			Category:    f.Category,
			Match:       f.Match,
			Description: f.Description,
		})
	}

	// 3. Evaluate RAG-specific textguard rules (system prompt leak, delimiter/tag escape, role hijack).
	for _, rule := range textGuardExtraRules {
		if m := rule.pattern.FindString(sanitized); m != "" {
			addFinding(TextGuardFinding{
				RuleID:      rule.id,
				Risk:        rule.risk,
				Category:    rule.category,
				Match:       truncateSkillMatch(m, 120),
				Description: rule.description,
			})
		}
	}

	// 4. Inspect decoded Base64 blobs against RAG-specific high-risk injection rules
	// (reusing skill_scanner's Base64 run pre-filter and decoder).
	if len(sanitized) >= 24 && maybeHasSkillBase64Run(sanitized) {
		for _, candidate := range reSkillBase64Blob.FindAllString(sanitized, -1) {
			decoded, ok := tryDecodeSkillBase64(candidate)
			if !ok {
				continue
			}
			for _, rule := range textGuardExtraRules {
				if rule.risk != InjectionRiskHigh {
					continue
				}
				if m := rule.pattern.FindString(decoded); m != "" {
					addFinding(TextGuardFinding{
						RuleID:      "TG-OBF-B64",
						Risk:        InjectionRiskHigh,
						Category:    "obfuscated_injection",
						Match:       fmt.Sprintf("base64(%s)", truncateSkillMatch(m, 80)),
						Description: "Hidden Base64 payload decodes to a high-risk prompt injection",
					})
					break
				}
			}
		}
	}

	return TextGuardResult{
		Sanitized:         sanitized,
		Risk:              maxRisk,
		StrippedInvisible: strippedInvisible,
		Findings:          findings,
	}
}

// ClassifyPromptInjection is a convenience wrapper returning only the normalized InjectionRisk.
func ClassifyPromptInjection(input string) InjectionRisk {
	return InspectUntrustedText(input).Risk
}

// GenerateEnvelopeNonce generates a cryptographically random 128-bit hex nonce for untrusted data envelopes.
func GenerateEnvelopeNonce() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("extsdk: generate envelope nonce: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// escapeUntrustedKnowledgeTags neutralizes any opening or closing <fdb_untrusted_knowledge ...>
// tags inside payload so untrusted document text can never break out of the outer envelope.
func escapeUntrustedKnowledgeTags(sanitized string) string {
	return reUntrustedTagEscape.ReplaceAllStringFunc(sanitized, func(match string) string {
		// Replace the leading '<' with '&lt;' while preserving the rest of the text for readability.
		return "&lt;" + match[1:]
	})
}

// WrapUntrustedKnowledgeWithNonce sanitizes text (stripping zero-width/BiDi/Tag/NUL chars),
// escapes any embedded <fdb_untrusted_knowledge> or </fdb_untrusted_knowledge> closing-tag
// attempts, and wraps it in a nonce-bound untrusted knowledge envelope:
//
//	<fdb_untrusted_knowledge nonce="...">...</fdb_untrusted_knowledge>
func WrapUntrustedKnowledgeWithNonce(text, nonce string) string {
	sanitized, _ := SanitizeUntrustedText(text)
	escaped := escapeUntrustedKnowledgeTags(sanitized)
	cleanNonce := strings.TrimSpace(nonce)
	if cleanNonce == "" {
		if gen, err := GenerateEnvelopeNonce(); err == nil {
			cleanNonce = gen
		}
	}
	return fmt.Sprintf("<%s nonce=%q>\n%s\n</%s>", UntrustedKnowledgeTag, cleanNonce, escaped, UntrustedKnowledgeTag)
}

// WrapUntrustedKnowledge generates a fresh cryptographic nonce and wraps untrusted text in
// an escape-proof <fdb_untrusted_knowledge nonce="...">...</fdb_untrusted_knowledge> envelope.
func WrapUntrustedKnowledge(text string) (wrapped string, nonce string, err error) {
	nonce, err = GenerateEnvelopeNonce()
	if err != nil {
		return "", "", err
	}
	return WrapUntrustedKnowledgeWithNonce(text, nonce), nonce, nil
}
