package meowcaller

import (
	"testing"

	waBinary "github.com/polymorfa/hypermeow/binary"
)

func relayTe2(relayID, name string, attrs waBinary.Attrs, ip byte) waBinary.Node {
	all := waBinary.Attrs{"relay_id": relayID, "relay_name": name}
	for k, v := range attrs {
		all[k] = v
	}
	return waBinary.Node{
		Tag:     "te2",
		Attrs:   all,
		Content: []byte{57, 144, ip, 57, 0x0d, 0x96},
	}
}

func relayTokenNode(id string, fill byte) waBinary.Node {
	return waBinary.Node{
		Tag:     "token",
		Attrs:   waBinary.Attrs{"id": id},
		Content: []byte{fill, fill, fill, fill},
	}
}

func TestParseRelayDataUsesCrossRegionXTokenID(t *testing.T) {
	relay := &waBinary.Node{
		Tag: "relay",
		Content: []waBinary.Node{
			relayTokenNode("0", 0x00),
			relayTokenNode("1", 0x01),
			relayTokenNode("2", 0x02),
			relayTe2("0", "maa3c02", waBinary.Attrs{"token_id": "1", "auth_token_id": "0"}, 209),
			relayTe2("1", "bom2c03", waBinary.Attrs{"token_id": "0", "auth_token_id": "0"}, 125),
			relayTe2("2", "bom5c01", waBinary.Attrs{"xtoken_id": "2", "xrtt_ms": "52", "auth_token_id": "1"}, 43),
		},
	}

	rd := parseRelayData(relay)
	ep := getMediaRelayEndpoint(rd, false)
	if ep == nil {
		t.Fatal("no endpoint selected")
	}
	if ep.relayName != "bom5c01" || ep.tokenID != 2 || !ep.xpop {
		t.Fatalf("selected %s token=%d xpop=%v, want bom5c01 token=2 xpop=true", ep.relayName, ep.tokenID, ep.xpop)
	}
	if !ep.hasXRTT || ep.xrttMs != 52 {
		t.Fatalf("xrtt_ms = %d (present %v), want 52", ep.xrttMs, ep.hasXRTT)
	}
	if got := rd.relayTokens[ep.tokenID]; len(got) != 4 || got[0] != 0x02 {
		t.Fatalf("token #%d = %x, want 02020202", ep.tokenID, got)
	}
}

func TestRelayTokenIDPrecedence(t *testing.T) {
	cases := []struct {
		tokenID  string
		xtokenID string
		want     uint32
		fromX    bool
	}{
		{"1", "2", 1, false},
		{"", "2", 2, true},
		{"abc", "2", 2, true},
		{"-1", "2", 2, true},
		{"", "abc", 0, false},
		{"", "", 0, false},
	}
	for _, tc := range cases {
		attrs := waBinary.Attrs{}
		if tc.tokenID != "" {
			attrs["token_id"] = tc.tokenID
		}
		if tc.xtokenID != "" {
			attrs["xtoken_id"] = tc.xtokenID
		}
		n := waBinary.Node{Tag: "te2", Attrs: attrs}
		got := relayTokenID(&n)
		fromX := relayTokenFromXToken(&n)
		if got != tc.want || fromX != tc.fromX {
			t.Fatalf("token_id=%q xtoken_id=%q -> (%d,%v), want (%d,%v)",
				tc.tokenID, tc.xtokenID, got, fromX, tc.want, tc.fromX)
		}
	}
}
