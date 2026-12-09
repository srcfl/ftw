package protocol

import (
	"strings"
	"testing"
)

func driverFixReport() CommunityCaseReport {
	source := "DRIVER = { id = \"meter\", version = \"1.0.1\" }\n"
	return CommunityCaseReport{
		Schema: CommunityCaseSchema, Title: "Meter reads zero", Summary: "It read 0 W.", Evidence: "Replay shows 1200 W.",
		Fix: CommunityFix{
			Kind: CommunityFixDriver, DriverID: "meter", DriverVersion: "1.0.1", BaseVersion: "1.0.0",
			BaseSHA256: strings.Repeat("a", 64), Source: source, SourceSHA256: CommunityDigest(source),
		},
		Box: CommunityBoxFacts{CoreVersion: "v0.187.0-beta.1", Arch: "arm64", Runtime: "native"},
	}
}

func coreFixReport() CommunityCaseReport {
	patch := "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n"
	return CommunityCaseReport{
		Schema: CommunityCaseSchema, Title: "Rounding", Summary: "Lost a watt.", Evidence: "go test passes.",
		Fix: CommunityFix{
			Kind: CommunityFixCore, BaseCommit: strings.Repeat("ab", 20), Patch: patch, PatchSHA256: CommunityDigest(patch),
			Candidate: "srcfl/ftw#2230",
		},
		Box: CommunityBoxFacts{CoreVersion: "v0.187.0-beta.1"},
	}
}

func reportCase(driverID, driverVersion string) CommunityCaseReport {
	return CommunityCaseReport{
		Schema: CommunityCaseSchema, Title: "Meter drops out at night", Summary: "Readings stop after 22:00.",
		Evidence: "Driver log shows timeouts every night from 22:03.",
		Fix:      CommunityFix{Kind: CommunityFixReport, DriverID: driverID, DriverVersion: driverVersion},
		Box:      CommunityBoxFacts{CoreVersion: "v0.187.0-beta.1"},
	}
}

func TestCommunityCaseCarriesExactlyOneFix(t *testing.T) {
	if driverFixReport().Validate() != nil || coreFixReport().Validate() != nil {
		t.Fatal("a valid fix was refused")
	}
	for name, change := range map[string]func(*CommunityCaseReport){
		"no fix":           func(r *CommunityCaseReport) { r.Fix = CommunityFix{} },
		"wrong hash":       func(r *CommunityCaseReport) { r.Fix.SourceSHA256 = strings.Repeat("0", 64) },
		"unchanged":        func(r *CommunityCaseReport) { r.Fix.BaseSHA256 = r.Fix.SourceSHA256 },
		"both kinds":       func(r *CommunityCaseReport) { r.Fix.Patch = "x" },
		"too large":        func(r *CommunityCaseReport) { r.Fix.Source = strings.Repeat("x", CommunityFixSourceMax+1) },
		"long evidence":    func(r *CommunityCaseReport) { r.Evidence = strings.Repeat("x", 2049) },
		"two-line title":   func(r *CommunityCaseReport) { r.Title = "a\nb" },
		"control text":     func(r *CommunityCaseReport) { r.Summary = "a\x1b[31m" },
		"no Core version":  func(r *CommunityCaseReport) { r.Box.CoreVersion = "" },
		"old schema":       func(r *CommunityCaseReport) { r.Schema = "ftw.community.case/1" },
		"bad driver id":    func(r *CommunityCaseReport) { r.Fix.DriverID = "../meter" },
		"upper-case hash":  func(r *CommunityCaseReport) { r.Fix.BaseSHA256 = strings.Repeat("A", 64) },
		"unknown runtime":  func(r *CommunityCaseReport) { r.Box.Runtime = "cloud" },
		"empty source":     func(r *CommunityCaseReport) { r.Fix.Source, r.Fix.SourceSHA256 = " ", CommunityDigest(" ") },
		"driver candidate": func(r *CommunityCaseReport) { r.Fix.Candidate = "x" },
	} {
		report := driverFixReport()
		change(&report)
		if report.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	core := coreFixReport()
	core.Fix.BaseCommit = "abc"
	if core.Validate() == nil {
		t.Error("a short base commit was accepted")
	}
	if CommunityRepository(driverFixReport().Fix) != "srcfl/device-drivers" || CommunityRepository(coreFixReport().Fix) != "srcfl/ftw" ||
		CommunityRepository(CommunityFix{Kind: "patch"}) != "" {
		t.Error("a fix goes to the wrong repository")
	}
	if !CommunityIssueURLValid("https://github.com/srcfl/device-drivers/issues/12") ||
		CommunityIssueURLValid("https://github.com/evil/ftw/issues/1") || CommunityIssueURLValid("https://github.com/srcfl/ftw/pull/1") {
		t.Error("issue links are not limited to FTW's repositories")
	}
}

// A report carries the box's evidence and no code. With a driver it goes to
// device-drivers, without one to FTW.
func TestCommunityReportCarriesNoCode(t *testing.T) {
	withDriver, plain := reportCase("meter", "1.0.0"), reportCase("", "")
	if withDriver.Validate() != nil || plain.Validate() != nil {
		t.Fatal("a valid report was refused")
	}
	if CommunityRepository(withDriver.Fix) != "srcfl/device-drivers" || CommunityRepository(plain.Fix) != "srcfl/ftw" {
		t.Error("a report goes to the wrong repository")
	}
	source := "return 1\n"
	for name, change := range map[string]func(*CommunityFix){
		"source":        func(f *CommunityFix) { f.Source, f.SourceSHA256 = source, CommunityDigest(source) },
		"source hash":   func(f *CommunityFix) { f.SourceSHA256 = CommunityDigest(source) },
		"base version":  func(f *CommunityFix) { f.BaseVersion = "1.0.0" },
		"base hash":     func(f *CommunityFix) { f.BaseSHA256 = strings.Repeat("a", 64) },
		"patch":         func(f *CommunityFix) { f.Patch, f.PatchSHA256 = "+x\n", CommunityDigest("+x\n") },
		"patch hash":    func(f *CommunityFix) { f.PatchSHA256 = CommunityDigest("+x\n") },
		"base commit":   func(f *CommunityFix) { f.BaseCommit = strings.Repeat("ab", 20) },
		"candidate":     func(f *CommunityFix) { f.Candidate = "srcfl/ftw#2230" },
		"id alone":      func(f *CommunityFix) { f.DriverVersion = "" },
		"version alone": func(f *CommunityFix) { f.DriverID = "" },
		"bad driver id": func(f *CommunityFix) { f.DriverID = "../meter" },
		"bad version":   func(f *CommunityFix) { f.DriverVersion = "1.0 beta" },
		"unknown kind":  func(f *CommunityFix) { f.Kind = "note" },
	} {
		report := reportCase("meter", "1.0.0")
		change(&report.Fix)
		if report.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	empty := reportCase("", "")
	empty.Evidence = " "
	if empty.Validate() == nil {
		t.Error("a report without evidence was accepted")
	}
}

// The setup boundary takes only the three actions, each with its own fields.
func TestSetupCommunityCaseActions(t *testing.T) {
	id := strings.Repeat("0f", 16)
	driver := &SetupCommunityFix{Kind: CommunityFixDriver, Device: "meter"}
	core := &SetupCommunityFix{Kind: CommunityFixCore, BaseCommit: strings.Repeat("ab", 20), Patch: "+x\n"}
	stage := func(fix *SetupCommunityFix) SetupCommunityCase {
		return SetupCommunityCase{Action: "stage", Title: "T", Summary: "S", Evidence: "E", Fix: fix}
	}
	report := &SetupCommunityFix{Kind: CommunityFixReport}
	deviceReport := &SetupCommunityFix{Kind: CommunityFixReport, Device: "meter"}
	for _, call := range []SetupCommunityCase{
		stage(driver), stage(core), stage(report), stage(deviceReport),
		{Action: "status"}, {Action: "send", ID: id}, {Action: "send", ID: id, Confirmed: true},
	} {
		raw, _ := Marshal(SetupCall{CommunityCase: &call})
		if _, err := DecodeSetupCall(raw); err != nil {
			t.Errorf("%+v refused: %v", call, err)
		}
	}
	for name, call := range map[string]SetupCommunityCase{
		"lookup":             {Action: "lookup"},
		"stage without fix":  stage(nil),
		"stage confirmed":    {Action: "stage", Title: "T", Summary: "S", Evidence: "E", Fix: driver, Confirmed: true},
		"driver with patch":  stage(&SetupCommunityFix{Kind: CommunityFixDriver, Device: "meter", Patch: "x"}),
		"core with device":   stage(&SetupCommunityFix{Kind: CommunityFixCore, Device: "meter", BaseCommit: core.BaseCommit, Patch: "x"}),
		"core without base":  stage(&SetupCommunityFix{Kind: CommunityFixCore, Patch: "x"}),
		"report with patch":  stage(&SetupCommunityFix{Kind: CommunityFixReport, Patch: "x"}),
		"report with base":   stage(&SetupCommunityFix{Kind: CommunityFixReport, BaseCommit: core.BaseCommit}),
		"report with build":  stage(&SetupCommunityFix{Kind: CommunityFixReport, Candidate: "srcfl/ftw#1"}),
		"two-line device":    stage(&SetupCommunityFix{Kind: CommunityFixReport, Device: "a\nb"}),
		"unknown kind":       stage(&SetupCommunityFix{Kind: "note"}),
		"send with text":     {Action: "send", ID: id, Title: "T"},
		"send with short id": {Action: "send", ID: "abc"},
		"status with id":     {Action: "status", ID: id},
	} {
		raw, _ := Marshal(SetupCall{CommunityCase: &call})
		if _, err := DecodeSetupCall(raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	raw, _ := Marshal(map[string]any{"community_case": map[string]any{"action": "status", "category": "crash"}})
	if _, err := DecodeSetupCall(raw); err == nil {
		t.Error("a field from the old schema was accepted")
	}
}
