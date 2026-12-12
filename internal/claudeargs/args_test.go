package claudeargs

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		args       []string
		keep       []string
		prompt     []string
		print, sub bool
	}{
		{nil, nil, nil, false, false},
		{[]string{"fix the bug"}, nil, []string{"fix the bug"}, false, false},
		{[]string{"--model", "opus", "-c"}, []string{"--model", "opus"}, nil, false, false},
		{[]string{"-r", "abc", "--permission-mode", "plan"}, []string{"--permission-mode", "plan"}, nil, false, false},
		{[]string{"-r", "--dangerously-skip-permissions"}, []string{"--dangerously-skip-permissions"}, nil, false, false},
		{[]string{"--resume=abc", "--fork-session", "--effort=high"}, []string{"--effort=high"}, nil, false, false},
		{[]string{"--add-dir", "/a", "/b", "--model", "x", "hi"}, []string{"--add-dir", "/a", "/b", "--model", "x"}, []string{"hi"}, false, false},
		{[]string{"-p", "summarise", "--output-format", "json"}, []string{"-p", "--output-format", "json"}, []string{"summarise"}, true, false},
		{[]string{"--session-id", "u", "--", "-not a flag"}, nil, []string{"-not a flag"}, false, false},
		{[]string{"auth", "status"}, nil, nil, false, true},
	}
	for _, c := range cases {
		p := Parse(c.args)
		if !reflect.DeepEqual(p.Keep, c.keep) || !reflect.DeepEqual(p.Prompt, c.prompt) || p.Print != c.print || p.Subcommand != c.sub {
			t.Errorf("Parse(%q) = %+v", c.args, p)
		}
	}
}

func TestResumeArgs(t *testing.T) {
	p := Parse([]string{"--model", "opus", "-c", "do it"})
	if got, want := p.ResumeArgs("S", ""), []string{"--model", "opus", "--resume", "S"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	if got, want := p.ResumeArgs("S", "continue"), []string{"--model", "opus", "--resume", "S", "--", "continue"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestSessionFields(t *testing.T) {
	p := Parse([]string{"--resume=abc", "--fork-session"})
	if !p.Resume || p.ResumeID != "abc" || !p.Fork {
		t.Errorf("%+v", p)
	}
	p = Parse([]string{"-r"})
	if !p.Resume || p.ResumeID != "" {
		t.Errorf("%+v", p)
	}
	p = Parse([]string{"--session-id", "u1", "-c"})
	if p.SessionID != "u1" || !p.Continue {
		t.Errorf("%+v", p)
	}
}
