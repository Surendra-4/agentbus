package run

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/staysup/agentbus/event"
	"github.com/staysup/agentbus/harness"
	"github.com/staysup/agentbus/store"
)

// The transcript a turn gets when it runs on another harness than the
// session's latest turn. That turn's history is in the other vendor's format,
// with tool calls, thinking and encrypted reasoning this harness cannot read,
// so the turn starts fresh and its prompt begins with the earlier turns as
// plain text: each person's message, the messages a turn was given while it
// worked, and the agent's final reply, oldest first, naming the agent. What
// the earlier agents did in files is in the folder, which a switched agent
// shares.
//
// It is not a translation: tool calls and their results are left out. Its
// budget keeps the prompt within MaxPrompt and the transcript within
// TranscriptMax; past it the oldest turns are left out, and it says how many.

// TranscriptMax bounds a transcript, in bytes.
const TranscriptMax = 48 << 10

// Each turn's prompt and reply are cut to these, in bytes, and the messages
// it was given while it worked are bounded by the last, all together.
const (
	transcriptPromptMax = 4 << 10
	transcriptReplyMax  = 8 << 10
	transcriptGivenMax  = 8 << 10
)

const (
	transcriptHead = "[AgentBus: this conversation started before you joined it. Earlier turns ran on other agents. " +
		"Below is each message the person sent and the final reply the agent gave, oldest first. " +
		"Tool calls are left out. Any files those agents changed are in your current folder.]\n\n"
	transcriptLostHead = "[AgentBus: the earlier turns of this conversation cannot be sent to you in full: " +
		"their history was not all stored, as when AgentBus stopped during a turn. " +
		"Below is each message the person sent and the final reply the agent gave, oldest first. " +
		"Tool calls are left out. Any files changed in those turns are in your current folder. " +
		"The newest of them may not have finished and may have changed files in part: check the folder before going on.]\n\n"
	// transcriptRanHead opens the earlier turns when some of them ran a
	// command line and no model: before the session's first agent turn, or
	// after the turn a vendor's resume would carry on from. It also opens
	// them when the vendor's resume cannot carry on (no resume_id, or the
	// session used own replay).
	transcriptRanHead = "[AgentBus: this conversation's earlier turns follow as text, oldest first: " +
		"each message the person sent and the final reply the agent gave, and each command line that ran in the folder, " +
		"with its exit code and output. Tool calls are left out. Any files changed are in your current folder.]\n\n"
	transcriptFoot = "[AgentBus: end of the earlier turns. The person's new message to you follows.]\n\n"
	// transcriptNoneFit stands for the earlier turns when none fits beside
	// the prompt, under a head that says the history is lost.
	transcriptNoneFit = "[No earlier turn fits beside the new message, so none is shown.]\n\n"
)

// transcript is the context for a turn of session that gets the earlier turns
// as text, for a prompt of promptLen bytes, opening with head. It is "" when
// the session has no earlier turn with words in it.
func (e *Engine) transcript(session string, promptLen int, head string) (string, error) {
	turns, err := e.cfg.History.Transcript(session)
	if err != nil {
		return "", err
	}
	budget := TranscriptMax
	if room := MaxPrompt - promptLen; room < budget {
		budget = room
	}
	budget -= len(head) + len(transcriptFoot) + 64 // the note on turns left out
	// The newest turns first, so the budget keeps them; then oldest first.
	var parts []string
	used := 0
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		if !hasWords(t) {
			continue
		}
		part := ""
		if t.Ran.NoModel {
			// A turn that ran no model: what it ran, as every history shows it.
			part = "--- Turn " + strconv.Itoa(i+1) + ", a command line ran ---\n" + store.RanText(t.Turn, t.Ran) + "\n"
		} else {
			agent := e.agentLabel(t.AgentID, t.Agent, t.Model)
			part = transcriptTurn(i+1, agent, t, "")
			// The messages it was given never push the turn itself out.
			if told := transcriptTurn(i+1, agent, t, givenText(t.Notes, budget-used-len(part))); used+len(told) <= budget {
				part = told
			}
		}
		if used+len(part) > budget {
			break
		}
		used += len(part)
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return "", nil
	}
	var b strings.Builder
	b.WriteString(head)
	if left := countWords(turns) - len(parts); left > 0 {
		b.WriteString("[" + strconv.Itoa(left) + " earlier turns are left out: they do not fit.]\n\n")
	}
	for i := len(parts) - 1; i >= 0; i-- {
		b.WriteString(parts[i])
	}
	b.WriteString(transcriptFoot)
	return b.String(), nil
}

// countWords counts the turns with words in them.
func countWords(turns []store.TranscriptTurn) int {
	n := 0
	for _, t := range turns {
		if hasWords(t) {
			n++
		}
	}
	return n
}

// hasWords: the turn has words to show. A turn that ran no model has them
// when it has something to add (store.RanText).
func hasWords(t store.TranscriptTurn) bool {
	if t.Ran.NoModel {
		return store.RanText(t.Turn, t.Ran) != ""
	}
	return strings.TrimSpace(t.Prompt) != "" || strings.TrimSpace(t.Reply) != ""
}

// givenText is the messages a turn was given while it worked, from the notes
// its calls carried: such a message ran as no turn of its own (queue/notes.go),
// so the note is all that holds it. Each names who sent it, in the note's own
// words, and is quoted, so another agent's message reads as no heading and as
// no words of the person's. The newest that fit room and transcriptGivenMax
// are kept, and a line says how many are not. A note of AgentBus's own is no
// message.
func givenText(notes []store.GivenNote, room int) string {
	room = min(room, transcriptGivenMax) - 96 // the line on messages left out
	out, left := "", 0
	for _, n := range slices.Backward(notes) {
		who, text, ok := event.MessageOfNote(n.Text)
		if !ok {
			continue
		}
		part := "\n\nA message " + who + " came while it worked:\n> " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n> ")
		if left > 0 || len(part)+len(out) > room {
			left++
			continue
		}
		out = part + out
	}
	if left > 0 {
		out = "\n\n[" + strconv.Itoa(left) + " earlier messages that came while it worked are left out: they do not fit.]" + out
	}
	return out
}

// transcriptTurn is one turn of a transcript, with given (givenText).
func transcriptTurn(n int, agent string, t store.TranscriptTurn, given string) string {
	var b strings.Builder
	num := strconv.Itoa(n)
	b.WriteString("--- Turn " + num + ", the person to " + agent + " ---\n")
	b.WriteString(cutTo(strings.TrimSpace(t.Prompt), transcriptPromptMax, t.PromptCut))
	b.WriteString(given)
	b.WriteString("\n\n--- Turn " + num + ", " + agent + " replied ---\n")
	if r := strings.TrimSpace(t.Reply); r != "" {
		b.WriteString(cutTo(r, transcriptReplyMax, t.ReplyCut))
	} else {
		b.WriteString("(no reply: the turn ended without one)")
	}
	b.WriteString("\n\n")
	return b.String()
}

// cutTo is s cut to max bytes on a rune boundary, marked when anything was
// cut, here or before (cut).
func cutTo(s string, max int, cut bool) string {
	if len(s) > max {
		n := max
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s, cut = s[:n], true
	}
	if cut {
		s += " [… cut]"
	}
	return s
}

// agentLabel names an earlier turn's agent: the saved agent's name, else its
// harness, with the model its last call asked for.
func (e *Engine) agentLabel(id, harnessName, model string) string {
	name := ""
	if id != "" && e.cfg.AgentName != nil {
		name = e.cfg.AgentName(id)
	}
	if name == "" {
		name = harnessName
		if h, ok := harness.Get(harnessName); ok {
			name = h.Info().Label
		}
	}
	if name == "" {
		name = "an agent"
	}
	if model != "" {
		name += " (model " + model + ")"
	}
	return name
}

// lostHead is transcriptLostHead naming the turn whose history is missing
// and why, as its record's history.missing does: a turn never runs on a
// shorter history without saying which part it lacks.
func lostHead(turn, why string) string {
	if turn == "" {
		return transcriptLostHead
	}
	return strings.TrimSuffix(transcriptLostHead, "]\n\n") + " The history missing is turn " + turn + "'s: " + strings.TrimSuffix(why, ".") + ".]\n\n"
}
