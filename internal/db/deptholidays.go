package db

import (
	"context"
	"strings"
	"time"

	"github.com/ringq-devs/orswitch/internal/config"
)

// Department holiday lists (RingQ's Accounts > Departments): a department's
// own holidays, on top of the domain's, and holidays on a weekday rule. The
// tables are q_department_holidays, q_departments, q_department_members and
// q_level_settings; RingQ's library/DepartmentHolidays.php is the reference
// for who a list closes.

// DeptMember is one row of q_department_members.
type DeptMember struct {
	Department, Extension string
	Primary               bool
}

// HolidayFollowers returns the department whose holiday list each extension
// follows. The user's own "holidays" setting wins, then the primary
// department's: "global" = no department list, "department:<uuid>" = that
// department's, "custom" on a user = their own holidays (no list), anything
// else = the primary department's own list.
func HolidayFollowers(departments map[string]bool, members []DeptMember, deptSetting, userSetting map[string]string) map[string]string {
	source := func(value, fallback string) string {
		switch {
		case value == "global":
			return ""
		case strings.HasPrefix(value, "department:"):
			if id := strings.TrimPrefix(value, "department:"); departments[id] {
				return id
			}
		}
		return fallback
	}
	primary := map[string]string{}
	seen := map[string]bool{}
	for _, m := range members {
		if !departments[m.Department] {
			continue
		}
		seen[m.Extension] = true
		if m.Primary {
			primary[m.Extension] = m.Department
		}
	}
	for ext := range userSetting {
		seen[ext] = true
	}
	out := map[string]string{}
	for ext := range seen {
		from := ""
		if p := primary[ext]; p != "" {
			from = source(deptSetting[p], p)
		}
		follow := from
		switch own := userSetting[ext]; own {
		case "":
		case "custom":
			follow = ""
		default:
			follow = source(own, from)
		}
		if follow != "" {
			out[ext] = follow
		}
	}
	return out
}

// ParseDepartmentHoliday reads a q_department_holidays row. only is the set
// of numbers its list closes (ignored for scope "global").
func ParseDepartmentHoliday(r map[string]string, only map[string]bool) (config.Holiday, bool) {
	month, year := atoi(r["month"], 0), atoi(r["year"], 0)
	if month < 1 || month > 12 {
		return config.Holiday{}, false
	}
	h := config.Holiday{Name: r["holiday_name"], Greeting: strings.TrimSpace(r["holiday_greeting"]), Recurring: year == 0,
		FromMin: -1, Exempt: map[string]bool{}}
	if strings.TrimSpace(r["scope"]) != "global" {
		h.Listed, h.Only = true, only
		if h.Only == nil {
			h.Only = map[string]bool{}
		}
	}
	if from, to := atoi(r["start_minute"], 0), atoi(r["end_minute"], 1440); (from != 0 || to != 1440) && from < to {
		h.FromMin, h.ToMin = from, to
	}
	if strings.TrimSpace(r["rule"]) == "weekday" {
		nth, wd := atoi(r["nth"], 0), atoi(r["weekday"], -1)
		if (nth < 1 || nth > 5) && nth != -1 || wd < 0 || wd > 6 {
			return config.Holiday{}, false
		}
		h.Nth, h.Weekday = nth, time.Weekday(wd)
		h.Start = config.Date{Year: year, Month: month, Day: 1}
		h.End = h.Start
		return h, true
	}
	day := atoi(r["day"], 0)
	if day < 1 || day > 31 {
		return config.Holiday{}, false
	}
	h.Start = config.Date{Year: year, Month: month, Day: day}
	h.End = h.Start
	if m2, d2 := atoi(r["month2"], 0), atoi(r["day2"], 0); m2 >= 1 && m2 <= 12 && d2 >= 1 && d2 <= 31 {
		h.End = config.Date{Year: year, Month: m2, Day: d2}
	}
	return h, true
}

func (s *Store) loadDepartmentHolidays(ctx context.Context, dom func(string) *config.Domain, hours func(*config.Domain) *config.OfficeHours, warn func(string, ...any)) error {
	if !s.HasTable("q_department_holidays") {
		return nil
	}
	holidays, err := s.jsonRows(ctx, `select to_jsonb(h) from q_department_holidays h order by month, day, holiday_name`)
	if err != nil {
		return err
	}
	if len(holidays) == 0 {
		return nil
	}
	type tenant struct {
		departments          map[string]bool
		members              []DeptMember
		deptSetting, userSet map[string]string
		extra                map[string][]string
	}
	tenants := map[string]*tenant{}
	of := func(domain string) *tenant {
		domain = strings.TrimSpace(domain)
		if tenants[domain] == nil {
			tenants[domain] = &tenant{departments: map[string]bool{}, deptSetting: map[string]string{}, userSet: map[string]string{}, extra: map[string][]string{}}
		}
		return tenants[domain]
	}
	if s.HasTable("q_departments") {
		rows, err := s.jsonRows(ctx, `select jsonb_build_object('d', domain_uuid, 'id', department_uuid) from q_departments`)
		if err != nil {
			return err
		}
		for _, r := range rows {
			of(r["d"]).departments[strings.TrimSpace(r["id"])] = true
		}
	}
	if s.HasTable("q_department_members") {
		rows, err := s.jsonRows(ctx, `select jsonb_build_object('d', domain_uuid, 'id', department_uuid, 'e', extension, 'p', is_primary) from q_department_members`)
		if err != nil {
			return err
		}
		for _, r := range rows {
			t := of(r["d"])
			t.members = append(t.members, DeptMember{Department: strings.TrimSpace(r["id"]), Extension: strings.TrimSpace(r["e"]), Primary: truthy(r["p"])})
		}
	}
	if s.HasTable("q_level_settings") {
		rows, err := s.jsonRows(ctx, `select jsonb_build_object('d', domain_uuid, 'l', level, 'o', owner, 'k', setting_key, 'v', setting_value)
			from q_level_settings where setting_key in ('holidays', 'holiday_numbers')`)
		if err != nil {
			return err
		}
		for _, r := range rows {
			t, owner, value := of(r["d"]), strings.TrimSpace(r["o"]), strings.TrimSpace(r["v"])
			switch {
			case r["k"] == "holiday_numbers" && r["l"] == "department":
				t.extra[owner] = SplitList(value)
			case r["k"] == "holidays" && r["l"] == "department":
				t.deptSetting[owner] = value
			case r["k"] == "holidays" && r["l"] == "user":
				t.userSet[owner] = value
			}
		}
	}
	closes := map[string]map[string]map[string]bool{} // domain -> department -> numbers
	for domain, t := range tenants {
		sets := map[string]map[string]bool{}
		add := func(department, number string) {
			if sets[department] == nil {
				sets[department] = map[string]bool{}
			}
			sets[department][number] = true
		}
		for ext, department := range HolidayFollowers(t.departments, t.members, t.deptSetting, t.userSet) {
			add(department, ext)
		}
		for department, numbers := range t.extra {
			for _, n := range numbers {
				add(department, n)
			}
		}
		closes[domain] = sets
	}
	for _, r := range holidays {
		domain, scope := strings.TrimSpace(r["domain_uuid"]), strings.TrimSpace(r["scope"])
		d := dom(domain)
		if d == nil {
			continue
		}
		var only map[string]bool
		if scope != "global" {
			if t := tenants[domain]; t == nil || !t.departments[scope] {
				continue // the department is gone: its list closes nobody
			}
			only = closes[domain][scope]
		}
		h, ok := ParseDepartmentHoliday(r, only)
		if !ok {
			warn("domain %s: department holiday %q has no valid date", d.Name, r["holiday_name"])
			continue
		}
		oh := hours(d)
		oh.Holidays = append(oh.Holidays, h)
	}
	return nil
}
