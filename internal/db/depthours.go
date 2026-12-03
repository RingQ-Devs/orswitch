package db

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/ringq-devs/orswitch/internal/config"
)

// Department office hours (RingQ's Accounts > Departments): a department's
// own week of opening hours and breaks in its own time zone, with Force In /
// Force Out. RingQ's library/DepartmentHours.php is the reference; the
// settings are rows of q_level_settings: "office_hours" (whose hours),
// "hours" (the week, JSON), "time_zone" and "hours_override".

// HoursSource returns the department whose own week a department gives its
// people: itself ("custom"), another one it follows ("department:<uuid>",
// one step only) or "" (the domain's hours).
func HoursSource(department string, officeHours map[string]string) string {
	switch v := officeHours[department]; {
	case v == "custom":
		return department
	case strings.HasPrefix(v, "department:"):
		if other := strings.TrimPrefix(v, "department:"); officeHours[other] == "custom" {
			return other
		}
	}
	return ""
}

// HoursFollowers returns the department whose hours each extension follows.
// The user's own "office_hours" wins ("global" or "custom" = not a
// department's; "department:<uuid>" = that one's), then the primary
// department. A department without hours of its own changes nothing.
func HoursFollowers(departments map[string]bool, members []DeptMember, deptSetting, userSetting map[string]string) map[string]string {
	primary := map[string]string{}
	seen := map[string]bool{}
	in := map[string]bool{} // "<extension>|<department>"
	for _, m := range members {
		if !departments[m.Department] {
			continue
		}
		seen[m.Extension] = true
		in[m.Extension+"|"+m.Department] = true
		if m.Primary {
			primary[m.Extension] = m.Department
		}
	}
	for ext := range userSetting {
		seen[ext] = true
	}
	out := map[string]string{}
	for ext := range seen {
		own := userSetting[ext]
		if own == "global" || own == "custom" {
			continue
		}
		department := primary[ext]
		// A chosen department counts only while the extension is still in it.
		if id := strings.TrimPrefix(own, "department:"); id != own && departments[id] && in[ext+"|"+id] {
			department = id
		}
		if department != "" && HoursSource(department, deptSetting) != "" {
			out[ext] = department
		}
	}
	return out
}

// ParseDepartmentWeek reads a department's "hours" setting:
// {"days": {"1".."7": {"open", "close", "break_start", "break_end"} |
// {"closed": true} | {"all_day": true}}, "closed_to", "break_to"} with day 1 =
// Sunday and minutes from midnight. closed_to and break_to are "" (message,
// then hang up), "voicemail" or a number.
func ParseDepartmentWeek(raw string) (work, brk [7]config.DayHours, closedTo, breakTo string, ok bool) {
	var week struct {
		Days map[string]struct {
			AllDay     bool `json:"all_day"`
			Closed     bool `json:"closed"`
			Open       *int `json:"open"`
			Close      *int `json:"close"`
			BreakStart *int `json:"break_start"`
			BreakEnd   *int `json:"break_end"`
		} `json:"days"`
		ClosedTo string `json:"closed_to"`
		BreakTo  string `json:"break_to"`
	}
	if json.Unmarshal([]byte(raw), &week) != nil || week.Days == nil {
		return work, brk, "", "", false
	}
	for dow := 1; dow <= 7; dow++ {
		day, found := week.Days[strconv.Itoa(dow)]
		if !found {
			continue // open all day
		}
		switch {
		case day.Closed:
			work[dow-1] = config.DayHours{Set: true} // From == To: closed all day
			continue
		case !day.AllDay && day.Open != nil && day.Close != nil && *day.Open >= 0 && *day.Close <= 1440 && *day.Open < *day.Close:
			work[dow-1] = config.DayHours{Set: true, From: *day.Open, To: *day.Close}
		}
		if day.BreakStart != nil && day.BreakEnd != nil && *day.BreakStart >= 0 && *day.BreakEnd <= 1440 && *day.BreakStart < *day.BreakEnd {
			brk[dow-1] = config.DayHours{Set: true, From: *day.BreakStart, To: *day.BreakEnd}
		}
	}
	return work, brk, strings.TrimSpace(week.ClosedTo), strings.TrimSpace(week.BreakTo), true
}

// forceStays is the end of a Force In / Force Out that holds until someone
// changes it (RingQ stores its end as 0).
var forceStays = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// ParseHoursOverride reads "in:<from>:<until>" / "out:..." (epoch seconds).
// Until 0 = it stays until someone changes it.
func ParseHoursOverride(v string) (mode string, from, until time.Time, ok bool) {
	f := strings.Split(strings.TrimSpace(v), ":")
	if len(f) != 3 || (f[0] != "in" && f[0] != "out") {
		return "", from, until, false
	}
	a, err1 := strconv.ParseInt(f[1], 10, 64)
	b, err2 := strconv.ParseInt(f[2], 10, 64)
	if err1 == nil && err2 == nil && a > 0 && b == 0 {
		return f[0], time.Unix(a, 0), forceStays, true
	}
	if err1 != nil || err2 != nil || a >= b {
		return "", from, until, false
	}
	return f[0], time.Unix(a, 0), time.Unix(b, 0), true
}

// deptAction turns a closed_to / break_to value into an action for ext.
func deptAction(to, ext, domain string) string {
	switch {
	case to == "":
		return ""
	case to == "voicemail":
		return "transfer:*99" + ext + " XML " + domain
	}
	for _, c := range to {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return "transfer:" + to + " XML " + domain
}

func (s *Store) loadDepartmentHours(ctx context.Context, dom func(string) *config.Domain, hours func(*config.Domain) *config.OfficeHours, warn func(string, ...any)) error {
	if !s.HasTable("q_level_settings") || !s.HasTable("q_departments") || !s.HasTable("q_department_members") {
		return nil
	}
	settings, err := s.jsonRows(ctx, `select jsonb_build_object('d', domain_uuid, 'l', level, 'o', owner, 'k', setting_key, 'v', setting_value)
		from q_level_settings where level in ('department', 'user') and setting_key in ('office_hours', 'hours', 'time_zone', 'hours_override')`)
	if err != nil {
		return err
	}
	type tenant struct {
		departments                           map[string]bool
		members                               []DeptMember
		source, week, zone, override, userSrc map[string]string
		userZone                              map[string]string
	}
	tenants := map[string]*tenant{}
	of := func(domain string) *tenant {
		domain = strings.TrimSpace(domain)
		if tenants[domain] == nil {
			tenants[domain] = &tenant{departments: map[string]bool{}, source: map[string]string{}, week: map[string]string{}, zone: map[string]string{},
				override: map[string]string{}, userSrc: map[string]string{}, userZone: map[string]string{}}
		}
		return tenants[domain]
	}
	any := false
	for _, r := range settings {
		t, owner, value := of(r["d"]), strings.TrimSpace(r["o"]), strings.TrimSpace(r["v"])
		switch r["l"] + "/" + r["k"] {
		case "department/office_hours":
			t.source[owner] = value
			any = any || value == "custom"
		case "department/hours":
			t.week[owner] = value
		case "department/time_zone":
			t.zone[owner] = value
		case "department/hours_override":
			t.override[owner] = value
		case "user/office_hours":
			t.userSrc[owner] = value
		case "user/time_zone":
			t.userZone[owner] = value
		}
	}
	if !any {
		return nil
	}
	rows, err := s.jsonRows(ctx, `select jsonb_build_object('d', domain_uuid, 'id', department_uuid) from q_departments`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		of(r["d"]).departments[strings.TrimSpace(r["id"])] = true
	}
	rows, err = s.jsonRows(ctx, `select jsonb_build_object('d', domain_uuid, 'id', department_uuid, 'e', extension, 'p', is_primary) from q_department_members`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		t := of(r["d"])
		t.members = append(t.members, DeptMember{Department: strings.TrimSpace(r["id"]), Extension: strings.TrimSpace(r["e"]), Primary: truthy(r["p"])})
	}
	for domain, t := range tenants {
		d := dom(domain)
		if d == nil {
			continue
		}
		for id := range t.source {
			if !t.departments[id] {
				delete(t.source, id) // the department is gone
			}
		}
		for ext, department := range HoursFollowers(t.departments, t.members, t.source, t.userSrc) {
			src := HoursSource(department, t.source)
			work, brk, closedTo, breakTo, ok := ParseDepartmentWeek(t.week[src])
			if !ok {
				warn("domain %s: department hours of %s could not be read", d.Name, src)
				continue
			}
			dh := &config.DeptHours{Work: work, Break: brk, ClosedAction: deptAction(closedTo, ext, d.Name), BreakAction: deptAction(breakTo, ext, d.Name)}
			// The person's own time zone wins over the department's.
			for _, zone := range []string{t.userZone[ext], t.zone[src]} {
				if zone == "" {
					continue
				}
				if loc, err := time.LoadLocation(zone); err == nil {
					dh.Loc = loc
					break
				}
			}
			if mode, from, until, ok := ParseHoursOverride(t.override[src]); ok {
				dh.Force, dh.ForceFrom, dh.ForceUntil = mode, from, until
			}
			oh := hours(d)
			if oh.Dept == nil {
				oh.Dept = map[string]*config.DeptHours{}
			}
			oh.Dept[ext] = dh
		}
	}
	return nil
}
