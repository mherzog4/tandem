// Command tandem is the host CLI. It wraps a terminal command (a coding
// agent like Claude Code, or any program) in a managed PTY and shares the
// session with browser guests. See prd.md.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"sync/atomic"

	"github.com/mherzog4/tandem/internal/adapter"
	"github.com/mherzog4/tandem/internal/board"
	"github.com/mherzog4/tandem/internal/broker"
	"github.com/mherzog4/tandem/internal/desktop"
	"github.com/mherzog4/tandem/internal/domainfile"
	"github.com/mherzog4/tandem/internal/e2e"
	"github.com/mherzog4/tandem/internal/extract"
	"github.com/mherzog4/tandem/internal/guard"
	"github.com/mherzog4/tandem/internal/hostlink"
	"github.com/mherzog4/tandem/internal/mirror"
	"github.com/mherzog4/tandem/internal/ptywrap"
	"github.com/mherzog4/tandem/internal/recap"
	"github.com/mherzog4/tandem/internal/record"
	"github.com/mherzog4/tandem/internal/redact"
	"github.com/mherzog4/tandem/internal/room"
	"github.com/mherzog4/tandem/internal/signer"
	"github.com/mherzog4/tandem/internal/trigger"

	"golang.org/x/term"
)

// version is overridden at release time via -ldflags "-X main.version=...".
var version = "0.0.1-dev"

// defaultRelay is the hosted relay tandem shares through when neither
// --relay nor TANDEM_RELAY is set. Overridable at build time via
// -ldflags "-X main.defaultRelay=wss://your-relay".
var defaultRelay = "wss://tandem-relay-production.up.railway.app"

// main is a thin wrapper so run's defers (recap write, link close,
// extractor stop, redaction summary) actually execute — os.Exit skips
// deferred calls, so the exit code must return up to here.
func main() { os.Exit(run()) }

func run() int {
	var desk *desktop.Driver // set by --desktop-control
	relayURL := flag.String("relay", "", "relay base URL (ws:// or wss://); overrides TANDEM_RELAY and the built-in default")
	noShare := flag.Bool("no-share", false, "run the agent locally with no relay/session (unshared)")
	noWait := flag.Bool("no-wait", false, "launch the agent immediately instead of pausing to share the link first")
	noMirror := flag.Bool("no-mirror", false, "don't mirror the Composer into the agent's input line (guests then compose in the panel; Ctrl-] pastes it)")
	noRedact := flag.Bool("no-redact", false, "disable secret masking in the guest stream (FR23; host always sees originals)")
	allow := flag.String("allow", "", "comma-separated guest emails allowed to join (FR22; claimed, not verified)")
	approve := flag.Bool("approve", false, "hold each guest in a waiting room until you admit them with Ctrl-G (link-leak defense)")
	recordIntent := flag.Bool("record", false, "declare the session recorded; guests must acknowledge before viewing (FR24)")
	strict := flag.Bool("strict-control", false, "halt every guest submit (Enter, approval keys, ▶ run) for you to confirm, instead of only the ones the guard flags")
	deskCtl := flag.Bool("desktop-control", false, "let the guest you pass control to drive this machine's real mouse and keyboard through your screen share (macOS: needs Accessibility; Linux: xdotool)")
	roomName := flag.String("room", "", "host a stable room link (saved in ~/.tandem/rooms) instead of a new link each session")
	showVersion := flag.Bool("version", false, "print version")
	flag.Parse()
	if *showVersion {
		fmt.Println("tandem", version)
		return 0
	}
	argv := flag.Args()
	if len(argv) == 0 {
		quickstart()
		return 2
	}

	// Relay resolution: --relay flag → TANDEM_RELAY env → built-in
	// default. --no-share opts out of sharing entirely.
	relay := *relayURL
	if relay == "" {
		relay = os.Getenv("TANDEM_RELAY")
	}
	if relay == "" {
		relay = defaultRelay
	}

	// Preflight subcommand: check the configured relay and terminal, then
	// exit. Runs before --no-share blanks the relay so it always probes one.
	if argv[0] == "doctor" {
		return doctor(relay)
	}
	// `tandem room NAME [rotate]` prints (or replaces) a stable link to
	// paste into Slack or a calendar invite, without starting a session.
	if argv[0] == "room" {
		return roomCmd(relay, argv[1:])
	}
	// Persistent Roam-style host: places, identities, multi-session workers.
	if argv[0] == "serve" {
		return serveCmd(relay, argv[1:])
	}
	if argv[0] == "plugin" {
		return pluginCmd(argv[1:])
	}
	if argv[0] == "machine" {
		return machineCmd(argv[1:])
	}
	if argv[0] == "terminal" {
		return terminalCmd(argv[1:])
	}

	if *noShare {
		relay = ""
	}

	agentKind := adapter.Detect(argv)
	opts := ptywrap.Options{}
	// sessionEnded runs the session-ended triggers after the agent exits
	// (shared sessions only); it blocks until they finish or time out.
	sessionEnded := func() {}
	if relay != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var link *hostlink.Link
		var err error
		if *roomName != "" {
			var rm room.Room
			if rm, err = room.Load(*roomName); err == nil {
				key, _ := e2e.DecodeKey(rm.Key) // validated by room.Load
				link, err = hostlink.ConnectRoom(ctx, relay, rm.Claim, key)
			}
		} else {
			link, err = hostlink.Connect(ctx, relay)
		}
		cancel()
		if err != nil {
			if *roomName != "" && strings.Contains(err.Error(), "409") {
				fmt.Fprintf(os.Stderr, "tandem: room %q is already live in another terminal\n", *roomName)
				return 1
			}
			fmt.Fprintf(os.Stderr, "tandem: could not reach the relay at %s\n", relay)
			fmt.Fprintf(os.Stderr, "        (%v)\n", err)
			fmt.Fprintln(os.Stderr, "        Set a different one with --relay wss://… or TANDEM_RELAY,")
			fmt.Fprintln(os.Stderr, "        or run unshared with --no-share.")
			return 1
		}
		defer func() { _ = link.Close() }()
		b := broker.New(link)
		b.Desktop = *deskCtl
		if *deskCtl {
			d, err := desktop.Start()
			if err != nil {
				fmt.Fprintf(os.Stderr, "tandem: --desktop-control: %v\n", err)
				return 1
			}
			desk = d
			defer desk.Close()
			fmt.Fprintln(os.Stderr, "tandem: desktop control ON: the guest you pass control to (Ctrl-]) drives your real mouse and keyboard through your screen share")
		}
		go b.Run()
		mirrorOn := !*noMirror
		fmt.Fprintf(os.Stderr, "tandem: session live — share %s\n", link.JoinURL)
		fmt.Fprintf(os.Stderr, "tandem: your host link (confirm powers, keep private) %s&h=%s\n", link.JoinURL, b.HostToken)
		if mirrorOn {
			fmt.Fprintln(os.Stderr, "tandem: Enter submits your terminal as usual · Ctrl-] pass control · Ctrl-\\ shutter · Ctrl-^ re-copy join link")
		} else {
			fmt.Fprintln(os.Stderr, "tandem: Ctrl-\\ shutter · Ctrl-] submit composer · Ctrl-^ re-copy join link")
		}
		if *allow != "" {
			link.SetAllowlist(strings.Split(*allow, ","))
			fmt.Fprintln(os.Stderr, "tandem: guest allowlist active (emails are claimed, not verified)")
		}

		// Waiting room (--approve): guests queue until the host admits the
		// next one with Ctrl-G. The queue is FIFO; a hostile link-holder
		// never reaches the terminal without an explicit admit.
		var pendMu sync.Mutex
		var pendCIDs []string
		pendName := map[string]string{}
		if *approve {
			link.SetApproval(true)
			fmt.Fprintln(os.Stderr, "tandem: approval mode on — guests wait until you admit them (Ctrl-G admits the next)")
			link.OnJoinRequest = func(name, cid string) {
				pendMu.Lock()
				pendCIDs = append(pendCIDs, cid)
				pendName[cid] = name
				n := len(pendCIDs)
				pendMu.Unlock()
				fmt.Fprintf(os.Stderr, "\r\ntandem: 🔔 %q wants to join (%d waiting) — Ctrl-G to admit\r\n", name, n)
				fmt.Fprint(os.Stdout, "\a")
			}
		}
		var rc *record.Recorder
		if *recordIntent {
			link.SetRecording(true)
			// Cast file sits beside the recap. Records the REDACTED
			// stream, so masked secrets stay masked in replay (FR19).
			castName := "tandem-cast-" + time.Now().Format("2006-01-02-1504") + ".cast"
			if f, err := os.Create(castName); err == nil {
				rc, _ = record.New(f, 120, 40)
				defer f.Close()
				fmt.Fprintf(os.Stderr, "tandem: recording to %s (guests must acknowledge)\n", castName)
			} else {
				fmt.Fprintf(os.Stderr, "tandem: could not open cast file: %v\n", err)
			}
		}

		// Serialize confirmed cards into the wrapped repo (FR14). The
		// working directory is where the agent runs, so DOMAIN.md lands
		// beside the code it describes. domainDirty flags that the model
		// changed since the last submit, so the agent can be told to
		// re-read it (CLAUDE.md imports load at conversation start only).
		var domainDirty atomic.Bool
		var recorder *recap.Recorder
		if cwd, err := os.Getwd(); err == nil {
			// Preload the Board from a previous session's domain.yaml
			// (FR20): the model accretes across meetings.
			if cards, err := domainfile.Load(cwd); err != nil {
				fmt.Fprintf(os.Stderr, "tandem: reading %s: %v (starting with an empty board)\n", domainfile.YAMLName, err)
			} else if len(cards) > 0 {
				b.Board.Load(cards)
				fmt.Fprintf(os.Stderr, "tandem: domain board preloaded — %d confirmed card(s) from %s\n", len(cards), domainfile.YAMLName)
			}
			// Post-session recap (FR18): snapshot start, record submits,
			// write markdown + broadcast to guests on exit.
			rec := recap.New(b.Board.Cards())
			defer func() {
				path, md, err := rec.WriteFile(b.Board.Cards(), cwd)
				if err != nil {
					fmt.Fprintf(os.Stderr, "tandem: writing recap: %v\n", err)
					return
				}
				fmt.Fprintf(os.Stderr, "tandem: session recap written to %s\n", path)
				_ = link.WriteControl(map[string]any{"type": "recap", "markdown": md})
			}()
			recorder = rec
			b.OnBoardChange = func(cards []board.Card) {
				wrote, err := domainfile.WriteFiles(cwd, cards)
				if err != nil {
					fmt.Fprintf(os.Stderr, "tandem: writing domain files: %v\r\n", err)
				}
				if wrote {
					domainDirty.Store(true)
				}
			}
			// Context injection adapter (FR15, PRD §8.3). Claude Code
			// gets the managed CLAUDE.md include; AGENTS.md-compatible
			// agents get the same file-based path. Prepend/clipboard modes
			// apply to the --no-mirror fallback submit path.
			switch agentKind {
			case adapter.KindClaude:
				if err := adapter.EnsureClaudeInclude(cwd); err != nil {
					fmt.Fprintf(os.Stderr, "tandem: CLAUDE.md include: %v\n", err)
				}
			case adapter.KindAgentsMD:
				if err := adapter.EnsureAgentsInclude(cwd); err != nil {
					fmt.Fprintf(os.Stderr, "tandem: AGENTS.md include: %v\n", err)
				} else {
					fmt.Fprintln(os.Stderr, "tandem: managed AGENTS.md block points the agent at DOMAIN.md")
				}
			case adapter.KindPrepend:
				if mirrorOn {
					fmt.Fprintln(os.Stderr, "tandem: Enter sends the visible line exactly; use --no-mirror for prepend-context fallback")
				} else {
					fmt.Fprintln(os.Stderr, "tandem: domain digest prepended to each submitted prompt")
				}
			case adapter.KindClipboard:
				if mirrorOn {
					fmt.Fprintln(os.Stderr, "tandem: Enter sends the mirrored line; use --no-mirror for clipboard fallback")
				} else {
					fmt.Fprintln(os.Stderr, "tandem: clipboard mode — Ctrl-] copies the composed prompt for you to paste")
				}
			}
		}
		// Domain extractor (FR12): watches the REDACTED transcript (the
		// same bytes guests see, so masked secrets never reach the
		// model) and proposes cards into the normal lifecycle. Off
		// unless ANTHROPIC_API_KEY is set.
		ext := extract.New(b.Board.Cards, b.ProposeCards)
		guestStream := io.Writer(link)
		// The recorder tees the redacted stream (added below, after
		// redaction) so the cast matches what guests saw. Board and
		// composer events are recorded via the broker hooks.
		if rc != nil {
			prevBoard := b.OnBoardChange
			b.OnBoardChange = func(cards []board.Card) {
				if prevBoard != nil {
					prevBoard(cards)
				}
				if j, err := json.Marshal(cards); err == nil {
					rc.Board(string(j))
				}
			}
			prevCompose := b.OnChange
			b.OnChange = func(text string) {
				if prevCompose != nil {
					prevCompose(text)
				}
				rc.Composer(text)
			}
		}
		if ext != nil {
			// Vocabulary drift flags (FR17) ride the same LLM pass.
			ext.OnDrift = func(conflicts []extract.Conflict) {
				_ = link.WriteControl(map[string]any{"type": "drift", "conflicts": conflicts})
			}
			go ext.Run()
			defer ext.Close()
			guestStream = io.MultiWriter(link, ext)
			fmt.Fprintln(os.Stderr, "tandem: domain extractor active (proposals + drift flags)")
		}
		// Recorder tees the (about-to-be-redacted) guest output so the
		// cast contains exactly what guests saw — masked secrets stay
		// masked in replay.
		if rc != nil {
			guestStream = io.MultiWriter(guestStream, rc)
		}

		opts.Tap = guestStream
		// Secret masking (FR23) sits between the PTY tap and the link:
		// strictly pre-encryption, guests only. The host terminal shows
		// originals; a bell rings when masking fires, and a count prints
		// at session end.
		var red *redact.Redactor
		if !*noRedact {
			red = redact.New(guestStream)
			red.OnRedact = func() { fmt.Fprint(os.Stdout, "\a") }
			opts.Tap = red
			defer func() {
				if n := red.Count.Load(); n > 0 {
					fmt.Fprintf(os.Stderr, "tandem: masked %d likely secret(s) from guests this session\n", n)
				}
			}()
		}
		opts.OnResize = func(cols, rows uint16) {
			_ = link.WriteControl(map[string]any{"type": "resize", "cols": cols, "rows": rows})
		}
		// Host-only submit path (FR8/FR21): with mirroring on, the
		// engineer's normal Enter submits the visible terminal line. With
		// --no-mirror, Ctrl-] flushes the Composer through the signing
		// chokepoint into the PTY. Guests have no message for either path.
		sign, err := signer.New()
		if err != nil {
			fmt.Fprintln(os.Stderr, "tandem:", err)
			os.Exit(1)
		}
		injector := ptywrap.NewInjector(signer.NewVerifier(sign.Public()))
		opts.Injector = injector

		// Mirror is created after the launch wait (below) so nothing
		// composed pre-launch double-injects. Submit bookkeeping refers to
		// it, so declare it here.
		var mir *mirror.Mirror
		var lastKey atomic.Int64
		recordSubmitted := func(text string, stats map[string]int) {
			if recorder != nil {
				recorder.RecordSubmit(text, stats)
			}
			if ext != nil {
				ext.NoteComposer(text)
			}
		}
		flushMirroredSubmit := func() {
			if mir != nil && !mir.InSync(b.Doc.Text()) {
				fmt.Fprint(os.Stderr, "\r\ntandem: latest guest text is still appearing in your prompt; press Enter again after it lands\r\n")
				return
			}
			text, stats := b.Flush()
			if text == "" {
				return
			}
			recordSubmitted(text, stats)
			if mir != nil {
				mir.Reset()
			}
			if domainDirty.Swap(false) {
				fmt.Fprint(os.Stderr, "\r\ntandem: DOMAIN.md changed; your prompt was sent as typed, so mention a re-read if needed\r\n")
			}
			fmt.Fprint(os.Stdout, "\a") // host cue: it ran
		}
		submitComposerFallback := func() {
			text, stats := b.Flush()
			if text == "" {
				return
			}
			recordSubmitted(text, stats)
			// Prepend the confirmed-card digest for agents without a
			// native include (Codex/Gemini/Aider); Claude Code reads
			// DOMAIN.md via the CLAUDE.md include instead.
			if agentKind == adapter.KindPrepend {
				text = adapter.PrependPrompt(agentKind,
					adapter.Digest(b.Board.Cards(), 1024), text)
			}
			if domainDirty.Swap(false) {
				text = "(The domain model changed — re-read DOMAIN.md before acting.)\n\n" + text
			}
			if agentKind == adapter.KindClipboard {
				fmt.Fprintf(os.Stdout, "\x1b]52;c;%s\a", base64.StdEncoding.EncodeToString([]byte(text)))
				fmt.Fprint(os.Stderr, "\r\ntandem: composed prompt copied to clipboard — paste to send\r\n")
				return
			}
			injector.Submit(sign.Sign(text))
			fmt.Fprint(os.Stdout, "\a") // host cue: it ran
		}

		// Terminal title presence: composed from the sharing state and the
		// live guest count, refreshed whenever either changes. Written as an
		// OSC title sequence so it never corrupts the wrapped TUI's screen.
		var titleMu sync.Mutex
		shuttered := false
		var shutterOn atomic.Bool // for the guard: it can't see the screen while the shutter is on
		guestN := 0
		setTitle := func() {
			titleMu.Lock()
			defer titleMu.Unlock()
			state := "● sharing live"
			if shuttered {
				state = "⏸ SHARING PAUSED"
			}
			if who := b.ControlHolder(); who != "" {
				state += " · 🎮 " + titleSafe(who) + " has control"
			}
			guests := ""
			switch {
			case guestN == 1:
				guests = " · 1 guest"
			case guestN > 1:
				guests = fmt.Sprintf(" · %d guests", guestN)
			}
			fmt.Fprintf(os.Stdout, "\033]0;tandem %s%s\007", state, guests)
		}
		link.OnGuestChange = func(n int) { guestN = n; setTitle() }

		// Triggers: host-installed scripts on session events. Guest
		// names are untrusted input; scripts receive them as plain env
		// values and must not eval them.
		trigDir := trigger.Dir()
		if n := len(trigger.Scripts(trigDir, trigger.SessionStarted)) + len(trigger.Scripts(trigDir, trigger.GuestJoined)) +
			len(trigger.Scripts(trigDir, trigger.GuestLeft)) + len(trigger.Scripts(trigDir, trigger.SessionEnded)); n > 0 {
			fmt.Fprintf(os.Stderr, "tandem: %d trigger script(s) active from %s\n", n, trigDir)
		}
		link.OnPresence = func(event, name, conn string) {
			ev := trigger.GuestJoined
			if event == "leave" {
				ev = trigger.GuestLeft
				if b.Leave(name, conn) && desk != nil {
					desk.ReleaseAll() // a leaving controller hands control back
				}
				setTitle()
			}
			trigger.Run(trigDir, ev, map[string]string{"AGENT": argv[0], "GUEST_NAME": name})
		}
		// started is replaced with the real session-started run at launch;
		// ended waits on it so the events always fire in order, even when
		// the agent exits before the start scripts finish.
		noStart := make(chan struct{})
		close(noStart)
		var started <-chan struct{} = noStart
		sessionEnded = func() {
			<-started
			<-trigger.Run(trigDir, trigger.SessionEnded, map[string]string{"AGENT": argv[0]})
		}
		startSession := func() {
			started = trigger.Run(trigDir, trigger.SessionStarted, map[string]string{"AGENT": argv[0]})
		}

		// Guest reactions flash in the host's title bar for a few seconds,
		// so the engineer sees them without looking away from the agent.
		b.OnReact = func(author, emoji string) {
			titleMu.Lock()
			fmt.Fprintf(os.Stdout, "\033]0;tandem %s %s\007", titleSafe(emoji), titleSafe(author))
			titleMu.Unlock()
			time.AfterFunc(3*time.Second, setTitle)
		}

		// Privacy shutter (FR4) on Ctrl-\. Intercepted bytes are
		// swallowed before the child, so the wrapped TUI never sees
		// them (it loses Ctrl-\/SIGQUIT — documented).
		opts.Intercepts = map[byte]func(){
			0x1C: func() { // Ctrl-\ : shutter
				shuttered = !shuttered
				shutterOn.Store(shuttered)
				link.SetShuttered(shuttered)
				fmt.Fprint(os.Stdout, "\a") // bell: state changed
				setTitle()
			},
			0x1E: func() { // Ctrl-^ : re-copy the join link to the clipboard
				copyToClipboard(link.JoinURL)
				titleMu.Lock()
				fmt.Fprint(os.Stdout, "\a\033]0;tandem ● link copied\007")
				titleMu.Unlock()
			},
		}
		if !mirrorOn {
			opts.Intercepts[0x1D] = submitComposerFallback // Ctrl-] : RUN the composed prompt
		} else {
			// Ctrl-] : pass control to the next guest, then back to you.
			opts.Intercepts[0x1D] = func() {
				b.CycleControl()
				if desk != nil {
					desk.ReleaseAll() // a drag in progress ends with the hand-off
				}
				fmt.Fprint(os.Stdout, "\a")
				setTitle()
			}
		}

		// A guest holding control may submit the shared prompt. The submit
		// runs here, on the host, through the same signed path as the
		// host's own Enter.
		//
		// The guard checks every guest-originated submit first and halts
		// dangerous ones. A halt drops only the Enter: the text stays in
		// the input line, so the host can read it and press Enter
		// themselves. The host's own Enter is never blocked.
		gd := guard.New()
		if gd.HasLLM() {
			fmt.Fprintln(os.Stderr, "tandem: prompt guard on (rules + LLM classifier) for guest submits")
		} else {
			fmt.Fprintln(os.Stderr, "tandem: prompt guard on (rules) for guest submits; set ANTHROPIC_API_KEY to add the LLM classifier")
		}
		// check is the one gate for every guest-originated submit. With
		// --strict-control it halts all of them: a classifier is a
		// denylist and can be dodged, the host's own Enter can't.
		check := func(text string) guard.Verdict {
			if *strict {
				return guard.Verdict{Danger: true, Reason: "strict control: confirm it yourself"}
			}
			return gd.Check(context.Background(), text)
		}
		if *strict {
			fmt.Fprintln(os.Stderr, "tandem: --strict-control: every guest submit waits for your Enter")
		}
		halt := func(who string, v guard.Verdict) {
			fmt.Fprint(os.Stdout, "\a")
			titleMu.Lock()
			fmt.Fprintf(os.Stdout, "\033]0;tandem ⛔ halted %s: %s (press Enter yourself to run it)\007", titleSafe(who), titleSafe(v.Reason))
			titleMu.Unlock()
			time.AfterFunc(6*time.Second, setTitle)
			_ = link.WriteControl(map[string]any{"type": "halted", "author": who, "reason": v.Reason})
		}
		b.OnControlSubmit = func(who string) {
			text := b.Doc.Text()
			if text == "" {
				return
			}
			// Off the broker goroutine: the LLM layer can take seconds.
			go func() {
				if v := check(text); v.Danger {
					halt(who, v)
					return
				}
				if b.Doc.Text() != text {
					return // edited while being checked; the guest can retry
				}
				if !mirrorOn {
					submitComposerFallback()
					return
				}
				if mir == nil || !mir.InSync(text) {
					return // still typing into the prompt; the guest can retry
				}
				injector.Submit(sign.SignRaw("\r"))
				flushMirroredSubmit()
				titleMu.Lock()
				fmt.Fprintf(os.Stdout, "\033]0;tandem ▶ %s ran the prompt\007", titleSafe(who))
				titleMu.Unlock()
				time.AfterFunc(3*time.Second, setTitle)
			}()
		}

		// Full remote control of the terminal: keys and xterm mouse
		// reports from the guest holding control, injected in order
		// through the signing chokepoint. Each submit key passes the
		// guard first: Enter always, and while an approval prompt is on
		// screen also the menu keys that answer it without Enter.
		type keyBurst struct{ who, data string }
		keysCh := make(chan keyBurst, 256)
		b.OnControlKeys = func(who, data string) {
			select {
			case keysCh <- keyBurst{who, data}:
			default: // ponytail: drop on overflow; a 256-burst backlog means the agent is stuck anyway
			}
		}
		// promptMark is the output position of the last answer (a host
		// keystroke or a delivered guest submit key). Only output after
		// it can hold a still-open approval prompt.
		var promptMark atomic.Int64
		go func() {
			var line guard.LineBuf
			inject := func(s string) {
				if s != "" {
					injector.Submit(sign.SignRaw(s))
					line.Feed(s)
				}
			}
			// An escape sequence split across bursts ("ESC [" then "Z")
			// must still be scanned whole, so an unfinished one at the end
			// of a burst is carried into the next. carrySent counts how
			// much of the carry already went to the agent: after 50 ms a
			// lone ESC is an Escape key press and goes out, but stays in
			// the carry, so whatever follows is still scanned with it.
			// ponytail: a partial like Alt-[ waits for the next key.
			var carry escCarry
			hold := time.NewTimer(time.Hour)
			hold.Stop()
			for {
				var kb keyBurst
				select {
				case k, ok := <-keysCh:
					if !ok {
						return
					}
					kb = k
				case <-hold.C:
					if esc := carry.timeout(); esc != "" {
						inject(esc)
					}
					continue
				}
				hold.Stop()
				data, sent, held := carry.next(kb.who, kb.data)
				if held {
					hold.Reset(50 * time.Millisecond)
				}
				approval := guard.PromptTail(guard.Screen(link.TailSince(promptMark.Load(), 4096)), 12)
				// With the shutter on, the screen is unknown: answer keys
				// count as submits, and every submit is halted below.
				hidden := shutterOn.Load()
				for data != "" {
					i := submitKeyIndex(data, approval != "" || hidden)
					if i < 0 {
						if sent < len(data) {
							inject(data[sent:])
						}
						break
					}
					if i > sent {
						inject(data[sent:i])
					}
					gate := line.String() + "\n" + approval
					if mirrorOn {
						gate = b.Doc.Text() + "\n" + gate
					}
					v := check(gate)
					if hidden {
						v = guard.Verdict{Danger: true, Reason: "privacy shutter on: the guard can't see the screen"}
					}
					if v.Danger {
						halt(kb.who, v)
						break // drop the submit key and the rest of this burst
					}
					n := submitKeyLen(data[i:])
					key := data[i : i+n]
					injector.Submit(sign.SignRaw(key[max(0, sent-i):]))
					promptMark.Store(link.Mark())
					approval = "" // answered; anything new arrives in a later burst
					if key == "\r" || key == "\n" {
						line.Reset()
						if mirrorOn {
							flushMirroredSubmit()
						}
					}
					data, sent = data[i+n:], 0
				}
			}
		}()

		// Desktop control (--desktop-control): the guest holding control
		// drives this machine's real mouse and keyboard through the host's
		// screen-share tile. Events go through the same broker secret
		// check; each Enter passes the guard with the line typed since
		// the last one. ponytail: the guard sees only typed text on the
		// desktop, not what a click lands on; --strict-control covers keys.
		if desk != nil {
			type deskEv struct{ who, raw string }
			deskCh := make(chan deskEv, 1024)
			b.OnControlDesktop = func(who, raw string) {
				select {
				case deskCh <- deskEv{who, raw}:
				default: // ponytail: drop on overflow, like keys
				}
			}
			go func() {
				var line guard.LineBuf
				for de := range deskCh {
					e, err := desktop.Parse(de.raw)
					if err != nil {
						continue
					}
					switch {
					case e.IsPaste():
						// The paste comes from the host's clipboard, and
						// the guard can't read it before an Enter runs it.
						halt(de.who, guard.Verdict{Danger: true, Reason: "paste stays with you"})
						continue
					case *strict && e.Unguardable():
						// Clicks and shortcuts can run things the guard
						// can't read; strict mode lets only plain typing,
						// moves, and scrolls through.
						halt(de.who, guard.Verdict{Danger: true, Reason: "strict control: clicks and shortcuts stay with you"})
						continue
					case e.IsSubmit():
						if v := check(line.String()); v.Danger {
							halt(de.who, v)
							continue
						}
						// Clear only on keys that run the line. A prefix or
						// mode key (Ctrl-X, Shift-Tab) keeps it, so a command
						// can't be split into pieces checked one by one.
						if e.RunsLine() {
							line.Reset()
						}
					case e.Text() != "":
						line.Feed(e.Text())
					}
					_ = desk.Send(e)
				}
			}()
		}

		// Ctrl-G admits the next waiting guest (only bound in --approve
		// mode so it stays a normal keystroke otherwise).
		if *approve {
			opts.Intercepts[0x07] = func() {
				pendMu.Lock()
				if len(pendCIDs) == 0 {
					pendMu.Unlock()
					return
				}
				cid := pendCIDs[0]
				pendCIDs = pendCIDs[1:]
				name := pendName[cid]
				delete(pendName, cid)
				remaining := len(pendCIDs)
				pendMu.Unlock()
				link.Admit(cid)
				fmt.Fprintf(os.Stderr, "\r\ntandem: admitted %q (%d still waiting)\r\n", name, remaining)
			}
		}

		// Auto-copy the guest link to the host's clipboard (OSC 52) so
		// there's nothing to select by hand.
		copyToClipboard(link.JoinURL)
		fmt.Fprintln(os.Stderr, "tandem: guest link copied to your clipboard")
		if mirrorOn {
			fmt.Fprintln(os.Stderr, "tandem: guest typing appears in your prompt — review, then press Enter like usual")
		}

		// Hold the agent until the host has shared the link — the agent's
		// full-screen TUI would otherwise hide it immediately. Skipped
		// with --no-wait or when stdin isn't a terminal.
		if !*noWait && term.IsTerminal(int(os.Stdin.Fd())) {
			// Let an early guest know nothing's wrong yet.
			_, _ = link.Write([]byte("\r\n⏳ waiting for the host to start the session…\r\n"))
			fmt.Fprintf(os.Stderr, "\ntandem: share the link, then press Enter to launch %s… ", argv[0])
			waitForEnter()
		}

		// Start live mirroring now that the agent is about to launch:
		// guest Composer edits inject into the agent's input line, pausing
		// whenever the host is typing. Wiring here (post-wait) avoids
		// double-injecting anything composed during the wait.
		if mirrorOn {
			opts.OnHostInput = func(p []byte) {
				lastKey.Store(time.Now().UnixNano())
				if containsSubmitKey(p) {
					flushMirroredSubmit()
				}
			}
			mir = mirror.New(
				func(raw string) { injector.Submit(sign.SignRaw(raw)) },
				func() bool { return time.Since(time.Unix(0, lastKey.Load())) < time.Second },
			)
			b.OnChange = mir.Update
			mir.Update(b.Doc.Text()) // reflect anything composed during the wait
		}
		// Any host keystroke answers (or takes over) an on-screen prompt.
		prevHost := opts.OnHostInput
		opts.OnHostInput = func(p []byte) {
			promptMark.Store(link.Mark())
			if prevHost != nil {
				prevHost(p)
			}
		}

		// Warn the host (never block: their Enter is the human gate) when
		// the guests' prompt starts to match a danger rule.
		var riskMu sync.Mutex
		lastRisk := ""
		prevChange := b.OnChange
		b.OnChange = func(text string) {
			if prevChange != nil {
				prevChange(text)
			}
			v := guard.Rules(text)
			riskMu.Lock()
			fresh := v.Reason != lastRisk
			lastRisk = v.Reason
			riskMu.Unlock()
			if fresh && v.Danger {
				fmt.Fprint(os.Stdout, "\a")
				titleMu.Lock()
				fmt.Fprintf(os.Stdout, "\033]0;tandem ⚠ risky prompt: %s\007", titleSafe(v.Reason))
				titleMu.Unlock()
				time.AfterFunc(5*time.Second, setTitle)
			}
		}
		startSession()
	}

	code, err := ptywrap.Run(argv, opts)
	sessionEnded()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tandem:", err)
		return 1
	}
	return code
}

// roomCmd prints a room's stable join link, creating the room on first
// use; "rotate" replaces its secrets so every old link stops working.
func roomCmd(relay string, args []string) int {
	if len(args) == 0 || len(args) > 2 || (len(args) == 2 && args[1] != "rotate") {
		fmt.Fprintln(os.Stderr, "usage: tandem room NAME [rotate]")
		return 2
	}
	load := room.Load
	if len(args) == 2 {
		load = room.Rotate
	}
	rm, err := load(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "tandem:", err)
		return 1
	}
	fmt.Println(roomLink(relay, rm))
	fmt.Fprintf(os.Stderr, "tandem: start it with: tandem --room %s <agent>\n", args[0])
	fmt.Fprintln(os.Stderr, "tandem: anyone with this link can join every session in the room; consider --approve")
	return 0
}

// roomLink builds the guest link without contacting the relay.
// ponytail: assumes the relay's public base URL is its ws URL with an
// http(s) scheme (true for the hosted relay and Railway deploys).
func roomLink(relay string, rm room.Room) string {
	base := strings.TrimSuffix(relay, "/")
	base = strings.Replace(base, "wss://", "https://", 1)
	base = strings.Replace(base, "ws://", "http://", 1)
	return base + "/s/" + room.ID(rm.Claim) + "#" + e2e.FragmentParam + "=" + rm.Key
}

// titleSafe strips control characters and caps length so guest-supplied
// text can't end the OSC title sequence early and inject escapes into
// the host's terminal.
func titleSafe(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 64 {
		s = string(r[:64])
	}
	return s
}

// submitKeys are the bytes that can run a line or change what runs in a
// shell or agent TUI: Enter (CR), Ctrl-J (LF), Ctrl-O (bash
// operate-and-get-next), Ctrl-X (prefix of edit-and-execute-command), and
// Ctrl-Z (suspends the agent to the shell).
const submitKeys = "\r\n\x0f\x18\x1a"

// harmlessSeq reports an escape sequence that can't submit or change a
// mode: Alt+key (ESC x), cursor and editing keys (CSI/SS3 arrows, Home,
// End, CSI n ~), function keys F1-F4, focus reports, and mouse reports.
// Everything else, such as Shift-Tab (CSI Z, which switches Claude Code's
// permission mode), keypad Enter (SS3 M), and modifyOtherKeys or kitty
// encodings of Enter/Tab (CSI 27;m;k ~, CSI ... u), is submit-class:
// deny by default, so a new encoding gets checked, not waved through.
func harmlessSeq(seq string) bool {
	switch {
	case len(seq) == 1:
		return true // a lone Escape press
	case len(seq) == 2:
		// Alt+key: only word motion and word delete are known inert;
		// other Meta bindings (Alt+M, Alt+P, ...) can switch modes.
		return strings.IndexByte("bfdBFD\x7f", seq[1]) >= 0
	case seq[1] == 'O':
		return len(seq) == 3 && strings.IndexByte("ABCDHFPQRS", seq[2]) >= 0
	case seq[1] != '[':
		return false
	case len(seq) == 6 && seq[2] == 'M':
		return true // X10 mouse report
	}
	params, f := seq[2:len(seq)-1], seq[len(seq)-1]
	if strings.HasPrefix(params, "<") {
		return (f == 'M' || f == 'm') && strings.Trim(params[1:], "0123456789;") == "" // SGR mouse
	}
	nums, ok := csiParams(params)
	if !ok {
		return false
	}
	switch {
	case f == 'I' || f == 'O': // focus in/out
		return len(nums) == 0
	case strings.IndexByte("ABCDHF", f) >= 0: // arrows, Home, End: [1;mod]
		return len(nums) == 0 || (len(nums) == 2 && nums[0] == 1 && nums[1] <= 16)
	case f == '~': // editing and function keys: key[;mod], exact key codes only
		if len(nums) == 0 || len(nums) > 2 || (len(nums) == 2 && nums[1] > 16) {
			return false
		}
		switch nums[0] {
		case 1, 2, 3, 4, 5, 6, 11, 12, 13, 14, 15, 17, 18, 19, 20, 21, 23, 24:
			return true
		}
	}
	return false
}

// escCarry holds an unfinished escape sequence between key bursts, so a
// sequence split across bursts ("ESC [" then "Z") is scanned whole.
// sent counts how much of buf already went to the agent.
type escCarry struct {
	buf  string
	sent int
	who  string
}

// next joins the carry with a new burst from who. It returns the bytes to
// scan, how many of them already went out (data[:sent]), and whether a
// new unfinished sequence is now held back.
func (c *escCarry) next(who, burst string) (data string, sent int, held bool) {
	if who != c.who {
		// Never glue one guest's unsent keys onto another's. What already
		// reached the agent stays: its parser still holds it, so the next
		// bytes are scanned with it.
		c.buf = c.buf[:c.sent]
	}
	data, sent = c.buf+burst, c.sent
	c.buf, c.sent, c.who = "", 0, who
	j := escPending(data)
	if j < 0 {
		return data, sent, false
	}
	if len(data)-j <= maxCarry {
		c.buf, c.sent = data[j:], max(0, sent-j)
	} else if sent > j {
		// Overlong: no key sequence. Drop its unsent bytes, but keep what
		// the agent already has open, so it is still scanned with later keys.
		c.buf, c.sent = data[j:sent], sent-j
	}
	return data[:j], min(sent, j), true
}

// timeout runs 50 ms after a burst left a sequence open. A lone ESC is an
// Escape key press: it goes out, but stays open for scanning. Any other
// partial waits for the next key to complete it.
func (c *escCarry) timeout() (send string) {
	if c.buf == "\x1b" && c.sent == 0 {
		c.sent = 1
		return c.buf
	}
	return ""
}

// maxCarry bounds an unfinished escape sequence held between bursts.
const maxCarry = 32

// csiParams parses "1;5" into numbers. Empty params give none; anything
// but digits and single semicolons, or a number over 255, fails.
func csiParams(p string) ([]int, bool) {
	if p == "" {
		return nil, true
	}
	var out []int
	for _, f := range strings.Split(p, ";") {
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 || n > 255 || strings.TrimLeft(f, "+-") != f {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// submitKeyLen is the length of the submit key at the start of s.
func submitKeyLen(s string) int {
	if s[0] == 0x1b {
		return guard.EscLen(s)
	}
	return 1
}

// escPending returns where an unfinished escape sequence starts at the
// end of s, or -1 when s ends cleanly.
func escPending(s string) int {
	j := strings.LastIndexByte(s, 0x1b)
	if j < 0 {
		return -1
	}
	t := s[j:]
	switch {
	case len(t) == 1:
		return j
	case strings.HasPrefix(t, "\x1b[M"):
		if len(t) < 6 {
			return j // X10 mouse report still missing coordinate bytes
		}
		return -1
	case guard.EscLen(t) < len(t):
		return -1 // the sequence ended before the burst did
	case t[1] == '[':
		if f := t[len(t)-1]; len(t) == 2 || f < 0x40 || f > 0x7e {
			return j // CSI without its final byte yet
		}
	case t[1] == 'O':
		if len(t) == 2 {
			return j
		}
	}
	return -1
}

// submitKeyIndex returns the index of the first byte in data that could
// submit something: any of submitKeys, and while an approval prompt is on
// screen also the keys that pick an answer (1-3, y, a). Well-formed
// escape sequences (arrows, mouse reports) are skipped so their bytes
// never count; guard.EscLen never skips a control byte, so a submit key
// can't hide inside a fake sequence.
func submitKeyIndex(data string, approval bool) int {
	for i := 0; i < len(data); i++ {
		c := data[i]
		if c == 0x1b {
			n := guard.EscLen(data[i:])
			if !harmlessSeq(data[i : i+n]) {
				return i
			}
			i += n - 1
			continue
		}
		if strings.IndexByte(submitKeys, c) >= 0 || (approval && strings.IndexByte("123yYaA", c) >= 0) {
			return i
		}
	}
	return -1
}

func containsSubmitKey(p []byte) bool {
	for _, b := range p {
		if b == '\r' || b == '\n' {
			return true
		}
	}
	return false
}

// copyToClipboard puts s on the host's terminal clipboard via OSC 52.
// A no-op on terminals that don't support it (harmless escape).
func copyToClipboard(s string) {
	fmt.Fprintf(os.Stdout, "\x1b]52;c;%s\a", base64.StdEncoding.EncodeToString([]byte(s)))
}

// waitForEnter blocks until the host presses Enter. It reads stdin one
// byte at a time (not buffered) so it consumes exactly the newline and
// leaves any later input for the agent's PTY.
func waitForEnter() {
	var b [1]byte
	for {
		n, err := os.Stdin.Read(b[:])
		if err != nil || (n > 0 && b[0] == '\n') {
			return
		}
	}
}
