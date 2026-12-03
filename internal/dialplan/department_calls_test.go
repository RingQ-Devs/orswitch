package dialplan

import (
	"os"
	"strings"
	"testing"
	"time"
)

// The call rules RingQ writes for "Calls between departments" and
// Boss/Secretary (ringq_core DepartmentCalls) are ordinary stored rules, so
// ORswitch follows them with no code of its own. testdata holds rules written
// by RingQ itself; this checks ORswitch reads them the way RingQ means them.
func TestDepartmentCallRules(t *testing.T) {
	xml, err := os.ReadFile("testdata/department_calls.xml")
	if err != nil {
		t.Fatal(err)
	}
	d := New()
	if n, err := d.LoadExtensions("acme.example", strings.NewReader(string(xml)), "testdata"); err != nil || n != 3 {
		t.Fatalf("load: %d rules, %v", n, err)
	}
	// from = the calling extension ("" for a call from outside), cid = the caller ID shown.
	hunt := func(from, cid, dest string, extra map[string]string) ([]Action, []string, testVars) {
		v := testVars{"effective_caller_id_number": from, "caller_id_number": cid, "destination_number": dest, "deptcall_sent": "", "bosssec_screened": ""}
		for k, val := range extra {
			v[k] = val
		}
		acts, matched, err := d.Hunt("acme.example", v, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return acts, matched, v
	}
	last := func(acts []Action) string {
		if len(acts) == 0 {
			return ""
		}
		return acts[len(acts)-1].App + " " + acts[len(acts)-1].Data
	}

	cases := []struct {
		name, from, cid, dest string
		extra                 map[string]string
		want                  string // the last action; "" = the call goes on to the extension
	}{
		{"Sales to Finance is barred: message, then ends", "1001", "1001", "1003", nil, "hangup CALL_REJECTED"},
		{"Sales to the boss goes to the extension Management chose", "1002", "1002", "1010", nil, "transfer 1011 XML acme.example"},
		{"once there, it is not sent on again", "1002", "1002", "1011", map[string]string{"deptcall_sent": "true"}, ""},
		{"Sales to Sales is open", "1001", "1001", "1002", nil, ""},
		{"Finance to Sales is open", "1003", "1003", "1001", nil, ""},
		{"someone in Sales and Finance may call Finance", "1005", "1005", "1004", nil, ""},
		{"a call from outside is never barred by departments", "", "1001", "1003", nil, ""},
		{"listed colleague rings the boss direct", "1003", "1003", "1010", nil, ""},
		{"listed colleague on the app (another SIP name) rings direct", "1003", "foa9te5a", "1010", nil, ""},
		{"another colleague goes to the secretary", "1004", "1004", "1010", nil, "transfer 1011 XML acme.example"},
		{"the secretary puts a call through", "1011", "6590000000", "1010", nil, ""},
		{"a listed outside number rings direct", "", "+6591234567", "1010", nil, ""},
		{"with a prefix in front too", "", "006591234567", "1010", nil, ""},
		{"a short listed number must match exactly", "", "1999", "1010", nil, "transfer 1011 XML acme.example"},
		{"any other outside number goes to the secretary", "", "6590000000", "1010", nil, "transfer 1011 XML acme.example"},
		{"an outside number that looks like a listed extension is not let in", "", "1003", "1010", nil, "transfer 1011 XML acme.example"},
		{"a call already screened is not screened twice", "", "6590000000", "1010", map[string]string{"bosssec_screened": "1010"}, ""},
		{"calls to the secretary are not touched", "", "6590000000", "1011", nil, ""},
	}
	for _, c := range cases {
		acts, matched, _ := hunt(c.from, c.cid, c.dest, c.extra)
		if got := last(acts); got != c.want {
			t.Errorf("%s: got %q (matched %v), want %q", c.name, got, matched, c.want)
		}
	}

	// The marks that stop a second pass are set on the call itself.
	if _, _, v := hunt("1002", "1002", "1010", nil); v["deptcall_sent"] != "true" {
		t.Errorf("barred call sent on without its mark: %v", v)
	}
	if _, _, v := hunt("", "6590000000", "1010", nil); v["bosssec_screened"] != "1010" {
		t.Errorf("screened call without its mark: %v", v)
	}
	if _, _, v := hunt("1003", "1003", "1010", nil); v["bosssec_screened"] != "" {
		t.Errorf("a direct call was marked as screened: %v", v)
	}
}
