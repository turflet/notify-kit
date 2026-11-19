package postgres

import (
	"reflect"
	"testing"
)

func TestTextArrayRoundTrip(t *testing.T) {
	in := []string{`a`, `b"c`, `d\e`, `x,y`, ``}
	v, _ := textArray(in).Value()
	if want := `{"a","b\"c","d\\e","x,y",""}`; v != want {
		t.Fatalf("got %s want %s", v, want)
	}
	if got := parseTextArray(v.(string)); !reflect.DeepEqual(got, in) {
		t.Fatalf("round trip: %q", got)
	}
	if got := parseTextArray(`{notifications:send,inbox:read}`); !reflect.DeepEqual(got, []string{"notifications:send", "inbox:read"}) {
		t.Fatalf("unquoted: %q", got)
	}
}
