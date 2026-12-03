package db

import (
	"testing"
	"time"

	"github.com/ringq-devs/orswitch/internal/config"
)

func TestHolidayFollowers(t *testing.T) {
	departments := map[string]bool{"d1": true, "d2": true, "d3": true, "d4": true}
	members := []DeptMember{
		{"d1", "1001", true}, {"d1", "1002", true}, {"d1", "1003", false}, {"d1", "1005", true},
		{"d2", "1003", true}, {"d2", "1004", true}, {"d3", "1006", true}, {"d4", "1007", true},
		{"gone", "1008", true},
	}
	dept := map[string]string{"d3": "department:d1", "d4": "global"}
	user := map[string]string{"1002": "department:d2", "1004": "global", "1005": "custom", "1009": "department:d2", "1010": "department:gone"}
	got := HolidayFollowers(departments, members, dept, user)
	want := map[string]string{"1001": "d1", "1002": "d2", "1003": "d2", "1006": "d1", "1009": "d2"}
	if len(got) != len(want) {
		t.Fatalf("followers = %v, want %v", got, want)
	}
	for ext, d := range want {
		if got[ext] != d {
			t.Errorf("%s follows %q, want %q", ext, got[ext], d)
		}
	}
}

func TestDepartmentHolidays(t *testing.T) {
	at := func(s string) time.Time {
		tm, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	parse := func(r map[string]string, only map[string]bool) config.Holiday {
		t.Helper()
		h, ok := ParseDepartmentHoliday(r, only)
		if !ok {
			t.Fatalf("row %v refused", r)
		}
		return h
	}
	sales := map[string]bool{"1001": true, "9000": true}
	oh := &config.OfficeHours{
		Exempt: map[string]bool{"1001": true, "5000": true},
		Holidays: []config.Holiday{
			parse(map[string]string{"scope": "d1", "holiday_name": "Kick-off", "rule": "weekday", "month": "9", "nth": "1", "weekday": "1", "start_minute": "0", "end_minute": "1440"}, sales),
			parse(map[string]string{"scope": "d1", "holiday_name": "Shutdown", "rule": "date", "month": "12", "day": "30", "month2": "1", "day2": "2"}, sales),
			parse(map[string]string{"scope": "d1", "holiday_name": "Eve", "rule": "date", "month": "12", "day": "24", "start_minute": "720", "end_minute": "1440"}, sales),
			parse(map[string]string{"scope": "global", "holiday_name": "Memorial", "rule": "weekday", "month": "5", "nth": "-1", "weekday": "1"}, nil),
			parse(map[string]string{"scope": "global", "holiday_name": "Leap", "rule": "weekday", "month": "2", "nth": "-1", "weekday": "2", "year": "2028"}, nil),
			parse(map[string]string{"scope": "d9", "holiday_name": "Nobody", "rule": "date", "month": "3", "day": "3"}, nil),
		},
	}
	for _, c := range []struct{ when, dest, name string }{
		{"2027-09-06 10:00", "1001", "Kick-off"}, // first Monday; a department list ignores the exempt list
		{"2027-09-06 10:00", "9000", "Kick-off"}, // the department's queue
		{"2027-09-06 10:00", "1002", ""},         // not in the department
		{"2027-09-13 10:00", "1001", ""},         // second Monday
		{"2027-09-07 10:00", "1001", ""},         // Tuesday
		{"2027-01-01 09:00", "1001", "Shutdown"}, // range over the new year
		{"2026-12-29 09:00", "1001", ""},
		{"2026-12-24 11:59", "1001", ""}, // half day: morning open
		{"2026-12-24 12:00", "1001", "Eve"},
		{"2027-05-31 10:00", "1002", "Memorial"}, // last Monday, for everyone
		{"2027-05-24 10:00", "1002", ""},
		{"2027-05-31 10:00", "5000", ""},     // exempt from holidays for everyone
		{"2028-02-29 10:00", "1002", "Leap"}, // last Tuesday of a leap February
		{"2028-02-22 10:00", "1002", ""},
		{"2029-02-27 10:00", "1002", ""}, // one year only
		{"2027-03-03 10:00", "1001", ""}, // a list nobody follows
	} {
		got := oh.Check(at(c.when), c.dest)
		name := ""
		if got != nil {
			name = got.Name
		}
		if name != c.name {
			t.Errorf("%s to %s: holiday %q, want %q", c.when, c.dest, name, c.name)
		}
	}
	for _, bad := range []map[string]string{
		{"rule": "weekday", "month": "9", "nth": "6", "weekday": "1"},
		{"rule": "weekday", "month": "9", "nth": "1", "weekday": "7"},
		{"rule": "date", "month": "13", "day": "1"},
		{"rule": "date", "month": "5", "day": "0"},
	} {
		if _, ok := ParseDepartmentHoliday(bad, nil); ok {
			t.Errorf("row %v accepted", bad)
		}
	}
}
