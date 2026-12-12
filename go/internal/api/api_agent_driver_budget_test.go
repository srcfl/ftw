package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTrialSpansForTest(t *testing.T, s *Server, spans ...trialSpan) {
	t.Helper()
	if err := s.writeTrialSpans(spans, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// Each trial is held to an hour. Three ended trials in a day use the budget,
// so reverting and starting again every hour does not keep a draft running.
func TestTrialBudgetCountsEndedTrialsInAnyTwentyFourHours(t *testing.T) {
	now := time.Now()
	hourAgo := func(h float64) int64 { return now.Add(-time.Duration(h * float64(time.Hour))).UnixMilli() }
	spans := []trialSpan{
		{File: "demo.lua", StartMS: hourAgo(5), EndMS: hourAgo(4)},
		{File: "demo.lua", StartMS: hourAgo(3), EndMS: hourAgo(2)},
		{File: "demo.lua", StartMS: hourAgo(1), EndMS: now.UnixMilli()},
		{File: "other.lua", StartMS: hourAgo(1), EndMS: now.UnixMilli()},
		{File: "demo.lua", StartMS: hourAgo(30), EndMS: hourAgo(25)},
	}
	if used := trialTimeUsed(spans, "demo.lua", now); used != trialBudget {
		t.Fatalf("used %v", used)
	}
	e := trialBudgetRefusal(spans, "demo.lua", now, time.Minute)
	if e == nil || e.status != 429 || e.code != labTrialBudget {
		t.Fatal("a fourth hour was allowed", e)
	}
	// The oldest hour leaves the window 19 hours from now.
	if fits := trialFitsAt(spans, "demo.lua", now, 10*time.Minute); fits.Sub(now).Round(time.Minute) != 19*time.Hour+10*time.Minute {
		t.Fatalf("fits in %v", fits.Sub(now))
	}
	if !strings.Contains(e.message, "19 h 01 min") || !strings.Contains(e.message, "driver editor") {
		t.Fatal(e.message)
	}
	if trialBudgetRefusal(spans, "other.lua", now, time.Hour) != nil {
		t.Fatal("another file shares this file's budget")
	}
	// A file FTW cannot read counts as a full budget on every file.
	if used := trialTimeUsed([]trialSpan{{File: trialBudgetAll, StartMS: hourAgo(3), EndMS: now.UnixMilli()}}, "x.lua", now); used != trialBudget {
		t.Fatalf("damaged budget used %v", used)
	}
}

func TestAnAssistantTrialMustFitTheDriversBudget(t *testing.T) {
	s, _, _, _ := loopServer(t)
	now := time.Now()
	writeTrialSpansForTest(t, s,
		trialSpan{File: "demo.lua", StartMS: now.Add(-23*time.Hour - 30*time.Minute).UnixMilli(), EndMS: now.Add(-22*time.Hour - 30*time.Minute).UnixMilli()},
		trialSpan{File: "demo.lua", StartMS: now.Add(-2 * time.Hour).UnixMilli(), EndMS: now.Add(-5 * time.Minute).UnixMilli()},
	)
	d := labStage(t, s, "assistant-a", loopDriver("1.0.1", "fix", true))
	w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Minutes: 10, Confirmed: true})
	if w.Code != 429 || reply.Code != labTrialBudget || !strings.Contains(reply.Error, "5 minutes left") || !strings.Contains(reply.Error, "0 h 35 min") {
		t.Fatal(w.Body)
	}
	if fileExists(filepath.Join(s.deps.UserDriverDir, "demo.lua")) {
		t.Fatal("a refused trial reached the device")
	}
	if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Minutes: 5, Confirmed: true}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "revert", Device: "demo-1"}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	// The revert closed the trial's span; it still counts, also after a
	// restart reads the file again.
	restarted := &Server{deps: &Deps{UserDriverDir: s.deps.UserDriverDir}}
	spans := restarted.readTrialSpans(time.Now())
	if len(spans) != 3 || spans[2].EndMS > time.Now().UnixMilli() || spans[2].EndMS < spans[2].StartMS {
		t.Fatalf("spans after revert: %+v", spans)
	}
	if used := trialTimeUsed(spans, "demo.lua", time.Now()); used < 2*time.Hour+55*time.Minute {
		t.Fatalf("a revert gave time back: %v", used)
	}
}

// The owner's own drafts in the driver editor are not counted.
func TestTheOwnersDraftIgnoresTheAssistantBudget(t *testing.T) {
	srv, _, _, _ := draftServer(t)
	now := time.Now()
	writeTrialSpansForTest(t, srv, trialSpan{File: "demo.lua", StartMS: now.Add(-3 * time.Hour).UnixMilli(), EndMS: now.UnixMilli()})
	if code, body := postDraft(t, srv, "demo", `{"lua":`+quote(draftLua)+`,"minutes":5}`); code != 200 {
		t.Fatal(code, body)
	}
}

// A budget file FTW cannot read never grants time.
func TestADamagedBudgetFileRefusesAssistantTrials(t *testing.T) {
	s, _, _, _ := loopServer(t)
	if err := os.MkdirAll(s.draftDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.trialBudgetPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := labStage(t, s, "assistant-a", loopDriver("1.0.1", "fix", true))
	if w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Minutes: 1, Confirmed: true}); w.Code != 429 || reply.Code != labTrialBudget {
		t.Fatal(w.Body)
	}
}
