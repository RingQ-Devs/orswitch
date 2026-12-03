package db

import (
	"strconv"
	"testing"
	"time"

	"github.com/ringq-devs/orswitch/internal/config"
)

func TestHoursFollowers(t *testing.T) {
	departments := map[string]bool{"d1": true, "d2": true, "d3": true}
	members := []DeptMember{
		{"d1", "1001", true}, {"d1", "1002", false}, {"d2", "1002", true}, {"d2", "1003", true},
		{"d3", "1004", true}, {"d3", "1005", true}, {"d3", "1006", true}, {"d1", "1005", false},
	}
	dept := map[string]string{"d1": "custom", "d2": "department:d1"}
	user := map[string]string{"1003": "global", "1005": "department:d1", "1006": "custom"}
	got := HoursFollowers(departments, members, dept, user)
	want := map[string]string{"1001": "d1", "1002": "d2", "1005": "d1"}
	if len(got) != len(want) {
		t.Fatalf("followers = %v, want %v", got, want)
	}
	for ext, d := range want {
		if got[ext] != d {
			t.Errorf("%s follows %q, want %q", ext, got[ext], d)
		}
	}
	// A chosen department counts only while the extension is in it.
	user["1004"] = "department:d1"
	if _, follows := HoursFollowers(departments, members, dept, user)["1004"]; follows {
		t.Error("1004 follows a department it is not in")
	}
	if HoursSource("d2", dept) != "d1" || HoursSource("d3", dept) != "" {
		t.Errorf("sources: d2 %q, d3 %q", HoursSource("d2", dept), HoursSource("d3", dept))
	}
}

func TestDepartmentHours(t *testing.T) {
	// Monday 09:00-18:00 with lunch 12:00-13:00, Saturday closed, the rest open all day.
	work, brk, closedTo, breakTo, ok := ParseDepartmentWeek(`{"days":{"1":{"all_day":true},"2":{"open":540,"close":1080,"break_start":720,"break_end":780},"7":{"closed":true}},"closed_to":"voicemail","break_to":""}`)
	if !ok || closedTo != "voicemail" || breakTo != "" {
		t.Fatalf("week not read: ok %v closed %q break %q", ok, closedTo, breakTo)
	}
	if _, _, _, _, ok := ParseDepartmentWeek("nope"); ok {
		t.Error("rubbish accepted")
	}
	sg, err := time.LoadLocation("Asia/Singapore")
	if err != nil {
		t.Skip("no time zone data")
	}
	dh := &config.DeptHours{Work: work, Break: brk, ClosedAction: deptAction(closedTo, "1001", "acme"), BreakAction: deptAction(breakTo, "1001", "acme"), Loc: sg}
	oh := &config.OfficeHours{
		// The domain's own hours would close 1001 all week: the department's take their place.
		WorkAction: "hangup:NORMAL_CLEARING", WorkOnly: map[string]bool{"1001": true, "1002": true},
		Dept: map[string]*config.DeptHours{"1001": dh},
	}
	for i := range oh.Work {
		oh.Work[i] = config.DayHours{Set: true}
	}
	at := func(s string) time.Time { // the domain runs on UTC; the department on Singapore time
		tm, err := time.ParseInLocation("2006-01-02 15:04", s, sg)
		if err != nil {
			t.Fatal(err)
		}
		return tm.UTC()
	}
	// 2026-12-07 is a Monday.
	for _, c := range []struct{ when, dest, why, action, greeting string }{
		{"2026-12-07 10:00", "1001", "", "", ""},
		{"2026-12-07 08:59", "1001", "closed", "transfer:*991001 XML acme", ""},
		{"2026-12-07 18:00", "1001", "closed", "transfer:*991001 XML acme", ""},
		{"2026-12-07 12:30", "1001", "break", "hangup:NORMAL_CLEARING", config.DeptBreakSound},
		{"2026-12-12 12:00", "1001", "closed", "transfer:*991001 XML acme", ""}, // Saturday
		{"2026-12-13 03:00", "1001", "", "", ""},                                // Sunday, open all day
		{"2026-12-07 10:00", "1002", "closed", "hangup:NORMAL_CLEARING", ""},    // not a follower: the domain's hours
	} {
		cl := oh.Check(at(c.when), c.dest)
		switch {
		case c.why == "" && cl != nil:
			t.Errorf("%s %s: closed (%s), want open", c.when, c.dest, cl.Why)
		case c.why != "" && (cl == nil || cl.Why != c.why || cl.Action != c.action || cl.Greeting != c.greeting):
			t.Errorf("%s %s: got %+v, want %s %s %s", c.when, c.dest, cl, c.why, c.action, c.greeting)
		}
	}

	mode, from, until, ok := ParseHoursOverride("out:" + itoa(at("2026-12-07 10:00").Unix()) + ":" + itoa(at("2026-12-07 18:00").Unix()))
	if !ok || mode != "out" {
		t.Fatal("override not read")
	}
	dh.Force, dh.ForceFrom, dh.ForceUntil = mode, from, until
	if cl := oh.Check(at("2026-12-07 11:00"), "1001"); cl == nil || cl.Why != "closed" {
		t.Errorf("Force Out: got %+v", cl)
	}
	dh.Force = "in"
	dh.ForceFrom, dh.ForceUntil = at("2026-12-07 18:00"), at("2026-12-08 09:00")
	if cl := oh.Check(at("2026-12-07 20:00"), "1001"); cl != nil {
		t.Errorf("Force In: closed (%s)", cl.Why)
	}
	if cl := oh.Check(at("2026-12-08 09:00").Add(-13*time.Hour), "1001"); cl != nil { // still inside the window
		t.Errorf("Force In window: closed (%s)", cl.Why)
	}
	if cl := oh.Check(at("2026-12-12 12:00"), "1001"); cl == nil {
		t.Error("after the Force In ended the week applies again")
	}
	// A force that stays until someone changes it (its end is stored as 0).
	mode, from, until, ok = ParseHoursOverride("out:" + itoa(at("2026-12-07 10:00").Unix()) + ":0")
	if !ok || mode != "out" {
		t.Fatal("staying override not read")
	}
	dh.Force, dh.ForceFrom, dh.ForceUntil = mode, from, until
	if cl := oh.Check(at("2027-06-01 11:00"), "1001"); cl == nil || cl.Why != "closed" {
		t.Errorf("staying Force Out half a year later: got %+v", cl)
	}
	dh.Force = "in"
	if cl := oh.Check(at("2027-06-05 23:00"), "1001"); cl != nil {
		t.Errorf("staying Force In: closed (%s)", cl.Why)
	}
	dh.Force = ""
	for _, bad := range []string{"", "in:5", "maybe:1:2", "in:9:3", "in:0:0"} {
		if _, _, _, ok := ParseHoursOverride(bad); ok {
			t.Errorf("override %q accepted", bad)
		}
	}
	if deptAction("9000", "1001", "acme") != "transfer:9000 XML acme" || deptAction("90 00", "1001", "acme") != "" {
		t.Error("destination action")
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
