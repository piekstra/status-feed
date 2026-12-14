package osc7501

import (
	"strings"
	"testing"
)

func TestEncode(t *testing.T) {
	p := 40
	cases := []struct {
		name string
		in   Report
		want string
	}{
		{"root working", Report{State: Working, App: "shipit"}, "\x1b]7501;state=working:app=shipit\x1b\\"},
		{"child with progress and text", Report{State: Working, ID: "deploy/us-east", Progress: &p, App: "shipit", Title: "Deploy", Msg: "Rolling\nout"},
			"\x1b]7501;state=working:id=deploy/us-east:progress=40:app=shipit:title=RGVwbG95:msg=Um9sbGluZyBvdXQ=\x1b\\"},
		{"blocked on permission", Report{State: Blocked, Kind: Permission, App: "shipit"}, "\x1b]7501;state=blocked:kind=permission:app=shipit\x1b\\"},
		{"clear a subtree", Report{State: Clear, ID: "deploy"}, "\x1b]7501;state=clear:id=deploy\x1b\\"},
	}
	for _, c := range cases {
		got, err := Encode(c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v\nwant %q", c.name, got, err, c.want)
		}
	}
}

func TestEncodeRefuses(t *testing.T) {
	p := 101
	for name, r := range map[string]Report{
		"unknown state":      {State: "paused"},
		"kind with working":  {State: Working, Kind: Auth},
		"progress over 100":  {State: Working, Progress: &p},
		"progress with done": {State: Done, Progress: new(int)},
		"clear with text":    {State: Clear, Msg: "bye"},
		"bad app":            {State: Working, App: "ship it"},
		"bad id":             {State: Working, ID: "a//b"},
		"deep id":            {State: Working, ID: strings.Repeat("a/", 8) + "a"},
	} {
		if _, err := Encode(r); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestTextIsCutWithinTheLimit(t *testing.T) {
	got, err := Encode(Report{State: Working, Title: strings.Repeat("é", MaxTitle)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 4096 || !strings.Contains(got, ":title=") {
		t.Errorf("report %d bytes", len(got))
	}
}
