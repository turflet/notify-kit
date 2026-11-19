package apikey

import (
	"bytes"
	"strings"
	"testing"
)

func TestGenerateValidateHash(t *testing.T) {
	g, err := Generate(EnvLive)
	if err != nil || !strings.HasPrefix(g.Raw, "nk_live_") || Validate(g.Raw) != nil {
		t.Fatalf("%+v %v", g, err)
	}
	g2, _ := Generate(EnvLive)
	if g.Raw == g2.Raw {
		t.Fatal("keys must be random")
	}
	for _, bad := range []string{"", "nk_live_short", "sk_live_" + g.Raw[8:], g.Raw + "x"} {
		if Validate(bad) == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	p1, p2 := []byte("pepper-one-0123456789012345678901"), []byte("pepper-two-0123456789012345678901")
	if !bytes.Equal(Hash(p1, g.Raw), Hash(p1, g.Raw)) || bytes.Equal(Hash(p1, g.Raw), Hash(p2, g.Raw)) {
		t.Fatal("hash must be deterministic and pepper-dependent")
	}
}
