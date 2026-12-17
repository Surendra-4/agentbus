package queue

import (
	"strings"
	"testing"

	"github.com/staysup/agentbus/ids"
)

// Every turn job gets its message's id from control when it is made, never
// from the caller: a key retry answers the same id, and a caller that sends
// one has it replaced.
func TestEveryTurnHasItsOwnMessageID(t *testing.T) {
	q, _ := open(t)
	a, err := askTurn(q, asked("p", "t_1", "p", 1), "k1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := askTurn(q, asked("p", "t_1", "p", 1), "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(a.Links.Message), "m_") || len(a.Links.Message) != 18 || a.Links.Message == b.Links.Message {
		t.Fatalf("messages %q and %q, want two distinct m_ ids", a.Links.Message, b.Links.Message)
	}
	again, err := askTurn(q, asked("p", "t_1", "p", 1), "k1")
	if err != nil || again.ID != a.ID || again.Links.Message != a.Links.Message {
		t.Fatalf("a key retry: %s %q %v, want %s %q", again.ID, again.Links.Message, err, a.ID, a.Links.Message)
	}
	// The id is not part of what was asked: a caller's own id is ignored by
	// the key check, and a new job's id is control's.
	l := asked("p", "t_1", "p", 1)
	l.Message = "m_callermade"
	if again, err := askTurn(q, l, "k1"); err != nil || again.ID != a.ID || again.Links.Message != a.Links.Message {
		t.Fatalf("a key retry naming its own message: %s %q %v", again.ID, again.Links.Message, err)
	}
	if c, err := askTurn(q, l, ""); err != nil || c.Links.Message == "m_callermade" || c.Links.Message == "" {
		t.Fatalf("a new job naming its own message: %q %v", c.Links.Message, err)
	}
}

// What a turn answers is fixed when its job is made: a caller's message
// answers itself, a delivered result the session's target then, and a turn
// made later never changes an earlier one's (CodeRabbit, two rounds on the
// earlier scan of the session's rows).
func TestAnsweringIsFixedWhenMade(t *testing.T) {
	q, _ := open(t)
	ask, err := askTurn(q, asked("p", "t_1", "p", 1), "")
	if err != nil {
		t.Fatal(err)
	}
	s := ask.Session
	in := func(l Links) Job {
		t.Helper()
		j, _, err := q.CreateTurnLinked(DefaultTeam, "", Spec{Harness: "claude", Session: ids.SessionID(s), Folder: "/x", Isolate: true, Prompt: "hi"}, l, testLimits, nil)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	result := func() Links {
		return Links{ResultOf: &ResultOf{Job: "job_r", Kind: KindTurn, Session: "s_review", Turn: "t_review"}}
	}
	// The thread hears its reviewer: a result delivered into it.
	heard := in(result())
	if heard.Links.Message == "" || heard.Links.Message == ask.Links.Message {
		t.Fatalf("the result's own message %q", heard.Links.Message)
	}
	if ask.Answering() != ask.Links.Message || heard.Answering() != ask.Links.Message {
		t.Fatalf("the ask answers %q, the result %q; want both the ask %q", ask.Answering(), heard.Answering(), ask.Links.Message)
	}
	// A follow-up ask, then a result after it: the result answers the
	// follow-up, and the earlier turns still answer the first ask.
	next := in(asked("p", "t_2", "p", 1))
	after := in(result())
	if next.Answering() != next.Links.Message || after.Answering() != next.Links.Message {
		t.Fatalf("the follow-up answers %q, the result after it %q; want %q", next.Answering(), after.Answering(), next.Links.Message)
	}
	for _, j := range []Job{ask, heard} {
		again, err := q.Get(DefaultTeam, j.ID)
		if err != nil || again.Answering() != ask.Links.Message {
			t.Fatalf("%s answers %q after the follow-up (%v), want %q", j.ID, again.Answering(), err, ask.Links.Message)
		}
	}
	// A result in a session with no turn answers nothing; so does a command.
	if (Job{Kind: KindExec}).Answering() != "" {
		t.Fatal("a command answers a message")
	}
	// A caller's answers is control's, never sent.
	l := asked("p", "t_3", "p", 1)
	l.Answers = "m_callermade"
	if c, err := askTurn(q, l, ""); err != nil || c.Answering() != c.Links.Message {
		t.Fatalf("a caller-sent answers: %q %v", c.Answering(), err)
	}
}

// aResult is the links of a result of other work, delivered into a session.
var aResult = Links{ResultOf: &ResultOf{Job: "job_r", Kind: KindTurn, Session: "s_review", Turn: "t_review"}}

// replyTo is the ask that work's answer names, delivered to another session.
func replyTo(t *testing.T, q *Queue, work Job) ids.MessageID {
	t.Helper()
	id, why, err := q.deliverResult(DefaultTeam, "on_1", job(t, q, "").Session, Maker{}, get(t, q, work.ID), nil, nil, nil, nil, nil)
	if err != nil || why != "" {
		t.Fatalf("deliver: %q %v", why, err)
	}
	return get(t, q, id).Links.ResultOf.ReplyTo
}

// What a session answers is "the latest message its session was given"
// (event.Origin's reply_to). A message withdrawn, or stopped before its turn
// started, never reached it: a result that comes later does not answer it, nor
// does one that came while the message waited and took it as its target.
// (Before, both did.) One given as a note did reach it, and so did one whose
// turn started, or failed.
func TestAMessageThatNeverReachedItsSessionIsNotAnswered(t *testing.T) {
	long := strings.Repeat("detail\n", 400) // too long for a note: it waits as a turn
	cancel := func(t *testing.T, q *Queue, _, m Job) {
		if _, err := q.Cancel(DefaultTeam, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	note := func(t *testing.T, q *Queue, ask, m Job) {
		notes, err := q.PendingNotes(DefaultTeam, ask.Session)
		if err != nil || len(notes) != 1 || notes[0].Message != m.Links.Message {
			t.Fatalf("the waiting notes: %+v %v", notes, err)
		}
		if err := q.NotesDelivered(DefaultTeam, ask.Session, ask.Turn, []int64{notes[0].ID}); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(*testing.T, *Queue, Job, Job) {}
	for _, c := range []struct {
		name, prompt string
		working      func(t *testing.T, q *Queue, ask, m Job) // done while the ask's turn runs
		end          Finish                                   // how the message's own turn ends, if a runner takes it
		started      bool                                     // whether that turn had started
		reached      bool
	}{
		{"withdrawn", "also the README", cancel, Finish{}, false, false},
		{"stopped while queued", long, cancel, Finish{}, false, false},
		{"stopped while it was set up", long, wait, Finish{Status: Cancelled}, false, false},
		{"stopped while it worked", long, wait, Finish{Status: Cancelled}, true, true},
		{"failed before it started", long, wait, Finish{Status: Failed, Reason: ReasonSetup}, false, true},
		{"given as a note", "also the README", note, Finish{}, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			q, _ := open(t)
			ask, at, r := running(t, q)
			m := message(t, q, ask.Session, steerSpec("", c.prompt), Links{})
			heard := message(t, q, ask.Session, steerSpec("", long), aResult)
			if heard.Answering() != m.Links.Message {
				t.Fatalf("a result that came while the message waited answers %q, want the message %q", heard.Answering(), m.Links.Message)
			}
			c.working(t, q, ask, m)
			if _, err := q.End(r.ID, at.ID, at.Number, firstEnd(ask, Finish{Status: Finished})); err != nil {
				t.Fatal(err)
			}
			if c.end.Status != "" {
				_, a := take(t, q, r)
				if c.started {
					if _, _, err := q.AddEvents(r.ID, a.ID, a.Number, 1, []AttemptEvent{{Kind: "turn.created"}}); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := q.End(r.ID, a.ID, a.Number, c.end); err != nil {
					t.Fatal(err)
				}
			}
			if get(t, q, m.ID).Ended == nil {
				t.Fatal("the message's job has not ended")
			}
			want := ask.Links.Message
			if c.reached {
				want = m.Links.Message
			}
			if got := message(t, q, ask.Session, steerSpec("", long), aResult).Answering(); got != want {
				t.Errorf("a later result answers %q, want %q (the ask %q, the message %q)", got, want, ask.Links.Message, m.Links.Message)
			}
			// Nor is a message sent since what the earlier result answered.
			message(t, q, ask.Session, steerSpec("", long), Links{})
			if got := replyTo(t, q, heard); got != want {
				t.Errorf("the answer of the result that came while it waited names %q, want %q (the ask %q, the message %q)", got, want, ask.Links.Message, m.Links.Message)
			}
		})
	}
}

// While the model's vendor is away, a go-on turn takes the target of a later
// turn that failed too (retry.go). That may be a message withdrawn since, and
// the go-on turn's answer then names the one before it. A result answers the
// latest message sent, not the go-on turn made after it. (Before, it answered
// what the go-on turn did.)
func TestAnswersThroughAnOutage(t *testing.T) {
	q, _ := open(t)
	long := strings.Repeat("detail\n", 400)
	away := Finish{Status: Failed, Reason: ReasonAgent, Unreached: true}
	ask, at, r := running(t, q)
	first := message(t, q, ask.Session, steerSpec("", long), aResult)
	next := message(t, q, ask.Session, steerSpec("", long), Links{})
	if _, err := q.End(r.ID, at.ID, at.Number, firstEnd(ask, away)); err != nil {
		t.Fatal(err)
	}
	if got := message(t, q, ask.Session, steerSpec("", long), aResult).Answering(); got != next.Links.Message {
		t.Errorf("a result after the go-on turn was made answers %q, want the latest message %q (the go-on turn answers %q)", got, next.Links.Message, ask.Links.Message)
	}
	gone := message(t, q, ask.Session, steerSpec("", long), Links{})
	heard := message(t, q, ask.Session, steerSpec("", long), aResult)
	if _, err := q.Cancel(DefaultTeam, gone.ID); err != nil {
		t.Fatal(err)
	}
	// The vendor stays away: each turn fails, and the go-on turn takes the
	// last one's target.
	for last := ""; last != heard.ID; {
		j, a := take(t, q, r)
		if _, err := q.End(r.ID, a.ID, a.Number, away); err != nil {
			t.Fatal(err)
		}
		last = j.ID
	}
	waiting, err := q.Waiting(DefaultTeam)
	if err != nil || len(waiting) != 1 || waiting[0].Links.Retry == nil || waiting[0].Answering() != gone.Links.Message {
		t.Fatalf("the go-on turn with the withdrawn message %q as its target: %+v %v", gone.Links.Message, waiting, err)
	}
	if got := replyTo(t, q, waiting[0]); got != next.Links.Message {
		t.Errorf("the go-on turn's answer names %q, want the message before the withdrawn one, %q", got, next.Links.Message)
	}
	// Stopped while it waits, the go-on turn takes nothing back: the ask it
	// repeats did reach the session.
	if _, err := q.Cancel(DefaultTeam, waiting[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := replyTo(t, q, first); got != ask.Links.Message {
		t.Errorf("the answer of a result from before the outage names %q, want the ask %q", got, ask.Links.Message)
	}
}

// A delivered result names the ask it answers, and has a message of its own.
func TestDeliveryRepliesToTheAsk(t *testing.T) {
	q, _ := open(t)
	r := runner(t, q, 5)
	parent := job(t, q, "")
	_, pa := take(t, q, r)
	if _, _, err := q.Start(r.ID, pa.ID, pa.Number, lease); err != nil {
		t.Fatal(err)
	}
	links := asked(parent.Session, parent.Turn, parent.Session, 1)
	child, err := askTurn(q, links, "")
	if err != nil {
		t.Fatal(err)
	}
	did, why, err := q.deliverResult(DefaultTeam, "on_1", parent.Session, Maker{Session: parent.Session, Turn: parent.Turn}, child, nil, nil, nil, nil, nil)
	if err != nil || why != "" || did == "" {
		t.Fatalf("deliver: %q %q %v", did, why, err)
	}
	d, err := q.Get(DefaultTeam, did)
	if err != nil {
		t.Fatal(err)
	}
	if d.Links.ResultOf == nil || d.Links.ResultOf.ReplyTo != child.Links.Message || child.Links.Message == "" {
		t.Fatalf("the delivery replies to %+v, want the ask %q", d.Links.ResultOf, child.Links.Message)
	}
	if d.Links.Message == "" || d.Links.Message == child.Links.Message || d.Links.Message == parent.Links.Message {
		t.Fatalf("the delivery's own message %q", d.Links.Message)
	}
	// An ask stopped before its turn started is still what its answer, that
	// it was stopped, names.
	if _, err := q.Cancel(DefaultTeam, child.ID); err != nil {
		t.Fatal(err)
	}
	if got := replyTo(t, q, child); got != child.Links.Message {
		t.Fatalf("the answer of an ask stopped in the queue names %q, want the ask %q", got, child.Links.Message)
	}
}
