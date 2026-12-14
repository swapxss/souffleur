package marker

import "testing"

func TestRoundTripAndState(t *testing.T) {
	m := Marker{V: Version, Build: "0.1.0+abc", Mode: "rewrite", Why: "ok", Pid: 42, Schema: 1, Dir: "0123456789ab"}
	raw := m.String()
	if len(raw) > MaxLen {
		t.Fatalf("too long: %d", len(raw))
	}
	got, ok := Parse(raw)
	if !ok || got.Build != m.Build || got.Pid != 42 || got.Dir != m.Dir || got.Schema != 1 {
		t.Fatalf("Parse(%q) = %+v %v", raw, got, ok)
	}
	for _, c := range []struct {
		raw    string
		pid    int
		schema int
		want   string
	}{
		{"", 42, 1, StateNone},
		{raw, 7, 1, StateInherited},
		{"garbage", 42, 1, StateInherited},
		{"v=2;pid=42", 42, 1, StateUnknownProtocol},
		{"v=1;pid=42;schema=2", 42, 1, StateNewerSchema},
		{raw, 42, 1, StateOurs},
	} {
		if _, s := State(c.raw, c.pid, c.schema); s != c.want {
			t.Errorf("State(%q, %d, %d) = %s, want %s", c.raw, c.pid, c.schema, s, c.want)
		}
	}
}
