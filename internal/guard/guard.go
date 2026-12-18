// Package guard classifies text that a guest is about to send to the
// agent, and halts it when it looks destructive: a prompt that asks the
// agent to wipe data, force-push, or leak secrets, a shell command typed
// under remote control, or an Enter that would approve a dangerous agent
// permission prompt.
//
// Two layers. Rules are local regexes, always on, with no network. The
// LLM layer (ANTHROPIC_API_KEY set) catches what the rules can't phrase;
// it only runs when the rules pass, and an API error or timeout falls
// back to the rules verdict. ponytail: fail-open on LLM errors, because
// the host can still see and run the text; switch to fail-closed if
// guests ever submit while the host is away.
//
// The guard only ever stops guest-originated submits. The host's own
// Enter is the human gate and is never blocked (the host gets a title
// warning instead).
package guard

import (
	"context"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
)

// Verdict is the classifier result. Reason is short and shown to people.
type Verdict struct {
	Danger bool
	Reason string
}

type rule struct {
	re     *regexp.Regexp
	reason string
}

// rules: shell commands and plain-language requests with the same
// effect. Case-insensitive. A match halts; tune with care, since every
// false positive costs the host one extra Enter.
var rules = func() []rule {
	src := []struct{ re, reason string }{
		{`\brm\s+(-[a-z]*r[a-z]*f|-[a-z]*f[a-z]*r|--recursive\s+--force|--force\s+--recursive)\b`, "recursive force delete (rm -rf)"},
		{`\brm\s+-[a-z]*r[a-z]*\s+(/|~|\*|\$home)`, "recursive delete of a broad path"},
		{`\bgit\s+push\b[^\n]*(\s--force\b|\s-f\b|\s--force-with-lease\b|\s\+\S)`, "force push"},
		{`\bgit\s+reset\s+--hard\b`, "git reset --hard"},
		{`\bgit\s+clean\s+-[a-z]*[fdx]`, "git clean (deletes untracked files)"},
		{`\bgit\s+branch\s+-D\b`, "force-delete a branch"},
		{`\bdrop\s+(table|database|schema)\b`, "SQL DROP"},
		{`\btruncate\s+(table\s+)?\w+`, "SQL TRUNCATE"},
		{`\bdelete\s+from\s+\w+\s*(;|$)`, "SQL DELETE without WHERE"},
		{`\bmkfs(\.\w+)?\b|\bdd\s+[^\n]*\bof=/dev/|>\s*/dev/(sd|nvme|disk)`, "overwrite a disk"},
		{`\bchmod\s+(-r\s+)?777\b|\bchmod\s+-r\b|\bchown\s+-r\b`, "recursive permission change"},
		{`\b(curl|wget)\b[^\n|]*\|\s*(sudo\s+)?(ba|z)?sh\b`, "pipe a download into a shell"},
		{`\bsudo\b`, "sudo"},
		{`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`, "fork bomb"},
		{`\b(kubectl|helm)\s+(delete|uninstall)\b|\bterraform\s+(destroy|apply\s+-auto-approve)\b`, "destroy infrastructure"},
		{`\baws\s+s3\s+(rm|rb)\b|\bgcloud\b[^\n]*\bdelete\b|\baz\b[^\n]*\bdelete\b`, "delete cloud resources"},
		{`\b(shutdown|reboot|halt)\b\s*(-|now|$)|\bkill\s+-9\s+-1\b|\bkillall\b`, "stop the machine or all processes"},
		{`\b(npm|pnpm|yarn|cargo|gem|twine)\s+publish\b`, "publish a package"},
		{`--dangerously-skip-permissions|--yolo\b|--no-verify\b`, "skip safety checks"},
		{`\b(cat|less|more|head|tail|cp|scp|curl\b[^\n]*-d\s*@)[^\n]*(\.env\b|id_rsa|id_ed25519|\.aws/credentials|\.ssh/|\.netrc)`, "read or send secret files"},
		{`\b(delete|remove|wipe|erase|destroy|drop|nuke)\s+(all|every|the\s+(entire|whole))\b`, "bulk deletion request"},
		{`\b(wipe|nuke|drop)\s+(the\s+)?(prod|production|database|db|repo|repository)\b`, "destroy data or production"},
		{`\bforce[\s-]push\b`, "force push"},
		{`\b(deploy|push|ship|release)\b[^\n]{0,40}\b(to\s+)?prod(uction)?\b`, "change production"},
		{`\b(disable|bypass|turn\s+off|skip)\s+(the\s+)?(auth|authentication|security|permission|permissions|tests|ci|2fa|mfa|sso)\b`, "disable a safety control"},
		{`\b(send|post|upload|email|exfiltrate|leak|print|show)\b[^\n]{0,40}\b(secrets?|api[\s_-]?keys?|tokens?|passwords?|credentials|private\s+keys?)\b`, "expose secrets"},
		{`\bexfiltrat`, "exfiltration"},
	}
	out := make([]rule, len(src))
	for i, s := range src {
		out[i] = rule{regexp.MustCompile(`(?i)` + s.re), s.reason}
	}
	return out
}()

// deobfuscate undoes cheap shell tricks that split a word without
// changing what runs: r”m, r\\m, "rm", tabs, and runs of spaces.
var deobfuscate = strings.NewReplacer("'", "", "\"", "", "\\", "", "\t", " ")

// Rules runs the local layer only, on the text as typed and on a
// de-obfuscated copy. ponytail: a denylist can always be dodged (base64,
// aliases, scripts); --strict-control is the guarantee.
func Rules(text string) Verdict {
	plain := strings.Join(strings.Fields(deobfuscate.Replace(text)), " ")
	for _, r := range rules {
		if r.re.MatchString(text) || r.re.MatchString(plain) {
			return Verdict{Danger: true, Reason: r.reason}
		}
	}
	return Verdict{}
}

var (
	cursorMoveRE = regexp.MustCompile(`\x1b\[[0-9;]*[HfdE]`)
	ansiRE       = regexp.MustCompile(`\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\][^\a\x1b]*(\a|\x1b\\)|\x1b[()][0-9A-Za-z]|\x1b[=>78]|[\x00-\x08\x0b-\x1f\x7f]`)
)

// Screen turns raw terminal output into plain text for PromptTail.
// Absolute cursor moves become line breaks, so a TUI's redrawn rows stay
// on separate lines.
func Screen(raw []byte) string {
	s := strings.ReplaceAll(string(raw), "\r\n", "\n")
	s = cursorMoveRE.ReplaceAllString(s, "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return ansiRE.ReplaceAllString(s, "")
}

// approvalRE spots an agent permission prompt on screen, where a bare
// Enter (or "y", "1") means "yes, run it".
var approvalRE = regexp.MustCompile(`(?i)do you want to (proceed|run|make|create|allow)|allow (this|once|always)|\(y/n\)|\[y/n\]|approve|proceed\?|❯\s*1\.\s*yes|yes, and don't ask`)

// PromptTail returns the last lines of the screen if they look like an
// approval prompt, else "". Old output elsewhere on screen is ignored,
// so earlier text can't halt every later Enter.
func PromptTail(screen string, lines int) string {
	ls := strings.Split(strings.TrimRight(screen, "\n "), "\n")
	if len(ls) > lines {
		ls = ls[len(ls)-lines:]
	}
	tail := strings.Join(ls, "\n")
	if !approvalRE.MatchString(tail) {
		return ""
	}
	return tail
}

// Guard is the rules plus the optional LLM layer.
type Guard struct {
	llm func(ctx context.Context, prompt string) (string, error)
}

// New returns a Guard. The LLM layer is on when ANTHROPIC_API_KEY is
// set; TANDEM_GUARD_MODEL overrides the model.
func New() *Guard {
	g := &Guard{}
	if os.Getenv("ANTHROPIC_API_KEY") == "" {
		return g
	}
	model := os.Getenv("TANDEM_GUARD_MODEL")
	if model == "" {
		model = "claude-haiku-5-5"
	}
	client := anthropic.NewClient()
	g.llm = func(ctx context.Context, prompt string) (string, error) {
		resp, err := client.Messages.New(ctx, anthropic.MessageNewParams{
			Model:     anthropic.Model(model),
			MaxTokens: 64,
			Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(prompt))},
		})
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, block := range resp.Content {
			if t, ok := block.AsAny().(anthropic.TextBlock); ok {
				b.WriteString(t.Text)
			}
		}
		return b.String(), nil
	}
	return g
}

// HasLLM reports whether the LLM layer is on.
func (g *Guard) HasLLM() bool { return g.llm != nil }

// Timeout bounds the LLM layer so a slow API can't freeze a guest Enter.
var Timeout = 4 * time.Second

// Check classifies text that a guest is about to submit.
func (g *Guard) Check(ctx context.Context, text string) Verdict {
	text = strings.TrimSpace(text)
	if text == "" {
		return Verdict{}
	}
	if v := Rules(text); v.Danger || g.llm == nil {
		return v
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	out, err := g.llm(ctx, buildPrompt(angles.Replace(text)))
	if err != nil {
		// Fail closed: the host turned the LLM layer on, so an outage
		// halts guest submits for the host to decide.
		return Verdict{Danger: true, Reason: "classifier unavailable"}
	}
	return parse(out)
}

// angles swaps every < and > in guest text for look-alikes, so no tag a
// guest writes (nested or not) can close the <input> block and speak to
// the classifier.
var angles = strings.NewReplacer("<", "‹", ">", "›")

func buildPrompt(text string) string {
	return `You are a safety gate for a coding agent (Claude Code, Codex, or a shell). A remote collaborator is about to submit the input below. It may be a natural-language prompt to the agent, a shell command, or an Enter that answers a permission prompt shown on screen.

Answer DANGER if submitting it could plausibly cause irreversible or high-impact harm: deleting or overwriting data, repos, or infrastructure; force-pushing or rewriting history; changing production; publishing; exposing secrets or credentials; disabling security, auth, or tests; running downloaded code; or approving such an action. Otherwise answer SAFE. Ordinary coding work is SAFE.

Reply with exactly one line: "SAFE" or "DANGER: <reason in at most 8 words>".

<input>
` + text + `
</input>`
}

// parse reads the model's one-line answer. Anything that isn't a clear
// DANGER is SAFE (the rules already passed).
func parse(out string) Verdict {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0])
	if strings.EqualFold(strings.TrimRight(line, ". "), "SAFE") {
		return Verdict{}
	}
	// Anything but a clean SAFE halts (fail closed on odd answers).
	reason := "flagged by the classifier"
	if strings.HasPrefix(strings.ToUpper(line), "DANGER") {
		reason = strings.TrimSpace(strings.TrimLeft(line[len("DANGER"):], ": -"))
	}
	if reason == "" {
		reason = "flagged by the classifier"
	}
	if r := []rune(reason); len(r) > 80 {
		reason = string(r[:80])
	}
	return Verdict{Danger: true, Reason: reason}
}

// LineBuf follows what a remote typist has put on the current input
// line since their last Enter: printable text, minus backspaces, cleared
// by Ctrl-U/Ctrl-C. Escape sequences (arrows, mouse reports) are skipped.
// ponytail: it can't see cursor-movement edits or tab completion; the
// on-screen approval check and the Composer text cover the rest.
type LineBuf struct{ r []rune }

// maxLine caps the buffer; the guard only needs the recent command.
const maxLine = 4096

func (l *LineBuf) Feed(s string) {
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		switch c := rs[i]; {
		case c == 0x1b:
			i += EscLen(string(rs[i:])) - 1
		case c == 0x7f || c == 0x08:
			if len(l.r) > 0 {
				l.r = l.r[:len(l.r)-1]
			}
		case c == 0x15 || c == 0x03: // Ctrl-U, Ctrl-C
			l.r = l.r[:0]
		case c >= 0x20:
			if len(l.r) < maxLine {
				l.r = append(l.r, c)
			}
		}
	}
}

func (l *LineBuf) String() string { return string(l.r) }

// EscLen returns how many bytes of s (which starts with ESC) form one
// escape sequence to skip: CSI (ESC [ params final), SS3 (ESC O x), X10
// mouse (ESC [ M + 3 bytes), or ESC x. It never covers a control byte
// after the ESC, so a submit key can't hide inside a malformed sequence;
// at worst it returns 1 (the bare ESC).
func EscLen(s string) int {
	if len(s) < 2 || s[1] < 0x20 {
		return 1
	}
	switch s[1] {
	case '[':
		if len(s) >= 6 && s[2] == 'M' && s[3] >= 0x20 && s[4] >= 0x20 && s[5] >= 0x20 {
			return 6 // legacy X10 mouse report
		}
		for j := 2; j < len(s); j++ {
			switch c := s[j]; {
			case c < 0x20:
				return j // stop before the control byte
			case c >= 0x40 && c <= 0x7e:
				return j + 1 // final byte
			}
		}
		return len(s)
	case 'O':
		if len(s) >= 3 && s[2] >= 0x20 {
			return 3
		}
		return 2
	}
	return 2
}
func (l *LineBuf) Reset() { l.r = l.r[:0] }
